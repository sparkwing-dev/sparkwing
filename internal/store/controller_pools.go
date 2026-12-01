package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// PoolAccessRule is one canonical repository and branch selector persisted for a pool.
type PoolAccessRule struct {
	ID             string
	Pool           string
	RepositoryKey  string
	Branch         string
	Source         string
	Route          string
	InstallationID int64
}

// ReadPoolAccess reads this tenant's access selectors and server-granted reservations.
func (t *Tenant) ReadPoolAccess(ctx context.Context) ([]PoolAccessRule, map[string][]string, error) {
	tx, err := t.s.beginSnapshotReadTx(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer rollbackOrLog(tx)
	rules, err := readPoolRulesTx(ctx, tx, t.team, "")
	if err != nil {
		return nil, nil, err
	}
	now := tx.now(ctx)
	rows, err := tx.queryContext(ctx, `SELECT prefix FROM capabilities WHERE team=? AND subject_kind='machine' AND bind_kind='none' AND parent_id IS NULL AND `+liveCredentialSQL("")+` ORDER BY subject_id,prefix`, t.team, now.UnixNano(), now.UnixNano())
	if err != nil {
		return nil, nil, err
	}
	var prefixes []string
	for rows.Next() {
		var prefix string
		if err := rows.Scan(&prefix); err != nil {
			rows.Close()
			return nil, nil, err
		}
		prefixes = append(prefixes, prefix)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	runners := map[string][]string{}
	for _, prefix := range prefixes {
		c, err := loadCapabilityTx(ctx, tx, prefix)
		if err != nil {
			return nil, nil, err
		}
		for _, pool := range c.ReservedPools {
			if !slices.Contains(runners[pool], c.Subject.ID) {
				runners[pool] = append(runners[pool], c.Subject.ID)
			}
		}
	}
	return rules, runners, tx.Commit()
}

func readPoolRulesTx(ctx context.Context, tx *storeTx, team Team, id string) ([]PoolAccessRule, error) {
	query := `SELECT id,pool,repo_key,branch,source,route FROM pool_access_rules WHERE team=?`
	args := []any{team}
	if id != "" {
		query += ` AND (id=? OR substr(id,1,?)=?)`
		args = append(args, id, len(id)+1, id+".")
	}
	rows, err := tx.queryContext(ctx, query+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []PoolAccessRule{}
	for rows.Next() {
		var rule PoolAccessRule
		if err := rows.Scan(&rule.ID, &rule.Pool, &rule.RepositoryKey, &rule.Branch, &rule.Source, &rule.Route); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

// WritePoolAccess atomically rechecks administration and bound installations before persisting selectors.
func (t *Tenant) WritePoolAccess(ctx context.Context, actor runstate.Actor, id string, rules []PoolAccessRule) (bool, error) {
	if id == "" || len(rules) == 0 {
		return false, authorityError(apierr.BadRequest, "pool rule requires selectors")
	}
	return inTxResult(ctx, t.s, func(tx *storeTx) (bool, error) {
		p, err := checkTeamAdministrationTx(ctx, tx, t.team, actor)
		if err != nil {
			return false, err
		}
		if err := advisoryLockTx(ctx, tx, "pool-rule:"+string(t.team)+":"+id); err != nil {
			return false, err
		}
		desired := make([]PoolAccessRule, len(rules))
		for i, rule := range rules {
			if rule.Pool == "" || !strings.HasPrefix(rule.RepositoryKey, "gh:") || rule.InstallationID <= 0 {
				return false, authorityError(apierr.BadRequest, "pool requires verified repository authority")
			}
			var found int64
			if err := tx.QueryRowContext(ctx, `SELECT installation_id FROM github_app_installations WHERE team=? AND installation_id=? AND suspended=0`+tx.forShare(), t.team, rule.InstallationID).Scan(&found); err != nil {
				return false, err
			}
			if rule.Branch != "" {
				selector, err := runspec.ParseBranchSelector([]string{rule.Branch})
				if err != nil {
					return false, authorityError(apierr.BadRequest, err.Error())
				}
				rule.Branch = selector[0]
				if strings.ContainsAny(rule.Branch, `[\`) {
					return false, authorityError(apierr.BadRequest, "pool rule branch patterns support only the * and ? wildcards")
				}
			}
			rule.ID = fmt.Sprintf("%s.%06d", id, i)
			rule.InstallationID = 0
			desired[i] = rule
		}
		existing, err := readPoolRulesTx(ctx, tx, t.team, id)
		if err != nil {
			return false, err
		}
		if len(existing) > 0 {
			if !reflect.DeepEqual(existing, desired) {
				return false, authorityError(apierr.Conflict, "idempotency key names another pool rule")
			}
			return true, nil
		}
		for _, rule := range desired {
			if _, err := tx.execContext(ctx, `INSERT INTO pool_access_rules(team,id,pool,repo_key,branch,source,route,created_by,created_at) VALUES (?,?,?,?,?,?,?,?,?)`, t.team, rule.ID, rule.Pool, rule.RepositoryKey, rule.Branch, rule.Source, rule.Route, p.Capability.Subject.ID, tx.now(ctx).UnixNano()); err != nil {
				return false, err
			}
		}
		return false, nil
	})
}

// DeletePoolAccess removes this pool's selected rule under current team administration.
func (t *Tenant) DeletePoolAccess(ctx context.Context, actor runstate.Actor, pool, id string) (bool, error) {
	if pool == "" || id == "" {
		return false, authorityError(apierr.BadRequest, "pool and rule are required")
	}
	return inTxResult(ctx, t.s, func(tx *storeTx) (bool, error) {
		if _, err := checkTeamAdministrationTx(ctx, tx, t.team, actor); err != nil {
			return false, err
		}
		result, err := tx.execContext(ctx, `DELETE FROM pool_access_rules WHERE team=? AND pool=? AND (id=? OR substr(id,1,?)=?)`, t.team, pool, id, len(id)+1, id+".")
		if err != nil {
			return false, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return false, err
		}
		return n > 0, nil
	})
}

// safety: the one pool access rule, read at every use (placement, secret release, OIDC), so
// removing a rule stops retries of older runs too. Branches are path.Match globs limited to
// * and ? by WritePoolAccess; an equal slash count keeps each wildcard in one path segment.
func (q *claimSQL) poolGrant(rule, provenance string) string {
	trust, ref := q.at(provenance, "trust"), `COALESCE(`+q.at(provenance, "ref")+`,'')`
	branch := `substr(` + ref + `,12)`
	glob := branch + ` GLOB ` + rule + `.branch`
	if q.dialect == DialectPostgres {
		glob = branch + ` LIKE replace(replace(replace(replace(replace(` + rule + `.branch,'\','\\'),'%','\%'),'_','\_'),'*','%'),'?','_') ESCAPE '\'`
	}
	slashes := func(v string) string { return `(length(` + v + `)-length(replace(` + v + `,'/','')))` }
	return `(` + trustIn(trust, runspec.AppRepositoryTrust()) + ` AND ` + rule + `.repo_key=` + q.provenRepository(provenance) +
		` AND (` + rule + `.source='' OR (` + rule + `.source='github_app' AND ` + trustIn(trust, runspec.AppDeliveryTrust()) + `))` +
		` AND (` + rule + `.branch='' OR (substr(` + ref + `,1,11)='refs/heads/' AND ` + slashes(rule+".branch") + `=` + slashes(branch) + ` AND ` + glob + `)))`
}

// safety: the one reservation predicate placement, OIDC and reserved secret release share: a
// claimant pool serves a unit only while a current rule grants it to the run's sealed identity
// and the unit's resolved requirements name it, so another still-allowed pool never stands in.
func (q *claimSQL) poolSatisfies(pool, team, selectors, provenance string) string {
	return `(EXISTS (SELECT 1 FROM pool_access_rules pr WHERE pr.team=` + team + ` AND pr.pool=` + pool + ` AND ` + q.poolGrant("pr", provenance) + `) AND ` +
		q.anyAlternative(selectors, func(alt string) string { return alt + `='pool='||` + pool }) + `)`
}

func (q *claimSQL) unitSelectors(kind, execution, request, specOptions string) string {
	options := `COALESCE(` + specOptions + `,` + q.at(request, "request", "options") + `,'{}')`
	selectors := `CASE WHEN ` + kind + `='node' THEN COALESCE(` + q.at(execution, "requires", "value") + `,'[]') ELSE COALESCE(` + q.at(options, "requires", "value") + `,'[]') END`
	runnerKind := q.at(request, "request", "options", "runner", "value", "kind")
	runnerValue := q.at(request, "request", "options", "runner", "value", "value")
	appended := `json_insert(` + selectors + `,'$[#]',` + runnerValue + `)`
	if q.dialect == DialectPostgres {
		appended = `((` + selectors + `)::jsonb || jsonb_build_array(` + runnerValue + `))::text`
	}
	return `CASE WHEN ` + runnerKind + `='label' THEN ` + appended + ` ELSE ` + selectors + ` END`
}

func unitPoolsTx(ctx context.Context, tx *storeTx, team Team, run string, kind capability.UnitKind, node string, reserved []string) ([]string, error) {
	if len(reserved) == 0 {
		return nil, nil
	}
	q := claimSQL{dialect: tx.dialect}
	pools, err := q.jsonParam(reserved)
	if err != nil {
		return nil, err
	}
	selectors := q.unitSelectors("u.kind", q.blob("n.execution_json"), q.blob("r.request_json"), q.at(q.blob("COALESCE(r.claim_spec_json,r.spec_json)"), "resolved", "settings", "options"))
	satisfies := q.poolSatisfies(q.text("pool.value"), "r.team", selectors, q.at(q.blob("r.request_json"), "provenance"))
	// safety: a relation names each argument once although the predicate reads the unit kind twice.
	query := `SELECT ` + q.text("pool.value") + ` FROM (SELECT CAST(? AS TEXT) AS kind,CAST(? AS TEXT) AS node) u CROSS JOIN runs r` +
		` LEFT JOIN nodes n ON n.team=r.team AND n.run_id=r.id AND n.node_id=u.node CROSS JOIN ` + q.array(pools, "pool") +
		` WHERE ` + satisfies + ` AND r.team=? AND r.id=?`
	q.args = append([]any{string(kind), node}, q.args...)
	rows, err := tx.queryContext(ctx, query, append(q.args, team, run)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var pool string
		if err := rows.Scan(&pool); err != nil {
			return nil, err
		}
		out = append(out, pool)
	}
	return out, rows.Err()
}

func (q *claimSQL) allowedPools(team, provenance string) string {
	from := ` FROM pool_access_rules pr WHERE pr.team=` + team + ` AND ` + q.poolGrant("pr", provenance)
	if q.dialect == DialectPostgres {
		return `(SELECT COALESCE(json_agg(DISTINCT pr.pool),'[]'::json)::text` + from + `)`
	}
	return `(SELECT json_group_array(pool) FROM (SELECT DISTINCT pr.pool` + from + `))`
}

func runPoolsTx(ctx context.Context, tx *storeTx, team Team, provenance runspec.Provenance) (pools, routed []string, err error) {
	body, err := json.Marshal(provenance)
	if err != nil {
		return nil, nil, err
	}
	q := claimSQL{dialect: tx.dialect}
	rows, err := tx.queryContext(ctx, `SELECT pr.pool,MAX(pr.route) FROM pool_access_rules pr CROSS JOIN (SELECT CAST(? AS TEXT) AS provenance) v WHERE pr.team=? AND `+q.poolGrant("pr", "v.provenance")+` GROUP BY pr.pool`, string(body), team)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	pools = []string{}
	for rows.Next() {
		var pool, route string
		if err := rows.Scan(&pool, &route); err != nil {
			return nil, nil, err
		}
		pools = append(pools, pool)
		if route != "" {
			routed = append(routed, pool)
		}
	}
	slices.Sort(pools)
	return pools, routed, rows.Err()
}
