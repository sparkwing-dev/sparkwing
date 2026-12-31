package userconfig

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/fssecure"
)

func TestFinalMachineSchema(t *testing.T) {
	cfg, err := Decode("machine.yaml", []byte(`profiles: {prod: {controller: {url: https://example.com, token: secret}}}
runner: {repos: [github.com/acme/repo], accept_working_tree: true, max_concurrent: 1, lease: 1m, heartbeat: 10s, spawn_policy: return-to-queue}
cache: {max_bytes: "0", max_entries: 0}
admission: {mode: custom, custom: {aging_every: 0, class_weight: {batch: 0}}}
machine: {box_id: machine-one}
dashboard: {address: '127.0.0.1:4344', read_only: true}
run: {submit_env_allow: []}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.MaxEntries == nil || *cfg.Cache.MaxEntries != 0 || cfg.Run.SubmitEnvAllow == nil || cfg.Run.CacheFrom != nil || cfg.Machine.BoxID == nil {
		t.Fatal("presence lost")
	}
}

func TestDashboardAllowedHosts(t *testing.T) {
	for _, host := range []string{"desk.example.ts.net", "Desk.Example.TS.NET"} {
		if _, err := Decode("machine.yaml", []byte("dashboard: {allowed_hosts: ["+host+"]}")); err != nil {
			t.Fatalf("allowed host %q: %v", host, err)
		}
	}
	for _, host := range []string{"", "localhost", "desk.localhost", "127.0.0.1", "[::1]", "https://desk.example", "desk.example:8443", "*.example", "desk.example/path", "desk.example.", "-desk.example", "desk..example", strings.Repeat("a", 64) + ".example"} {
		_, err := Decode("machine.yaml", []byte(fmt.Sprintf("dashboard: {allowed_hosts: [%q]}", host)))
		if err == nil || !strings.Contains(err.Error(), "dashboard.allowed_hosts") {
			t.Fatalf("invalid host %q: %v", host, err)
		}
	}
}

func TestRejectMalformedMachine(t *testing.T) {
	for _, raw := range []string{"machine: {box_id: ''}", "agent: {}", "logs: {}", "runner: {gitcache: x}", "runner: {allow_repos: []}", "run: {dispatch_wait: 1m}", "profiles: {p: {backend: x}}", "cache: null", "cache: {max_entries: 1, max_entries: 2}", "{}\n---\n{}", "runner: {max_concurrent: 0}", "runner: {lease: 0s}", "runner: {heartbeat: 0s}", "runner: {accept_working_tree: true}", "debug: {pause_timeout: 0s}", "admission: {mode: wrong}", "dashboard: {address: '0.0.0.0:4343'}", "dashboard: {address: 'localhost:4343'}", "dashboard: {address: '127.0.0.1'}", "dashboard: {bind: x}"} {
		t.Run(raw, func(t *testing.T) {
			_, err := Decode("machine.yaml", []byte(raw))
			if err == nil {
				t.Fatal("accepted invalid YAML")
			}
			if !strings.Contains(err.Error(), "machine.yaml") || !strings.Contains(err.Error(), "line") {
				t.Fatalf("missing location: %v", err)
			}
		})
	}
}

func TestRunnerLabelsReserveCloudPrefix(t *testing.T) {
	for _, label := range []string{"sparkwing-16cpu", " sparkwing-future "} {
		_, err := Decode("machine.yaml", []byte("runner: {labels: ["+label+"]}"))
		if err == nil || !strings.Contains(err.Error(), "runner.labels") || !strings.Contains(err.Error(), "belong to Sparkwing Cloud") {
			t.Fatalf("reserved label %q: %v", label, err)
		}
	}
	if _, err := Decode("machine.yaml", []byte("runner: {labels: [team-16cpu, gpu]}")); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerLabelsIgnoreGrantedFactsWithLocatedWarning(t *testing.T) {
	if _, err := Decode("machine.yaml", []byte("runner: {labels: [host=mybox, '']}")); err == nil || !strings.Contains(err.Error(), "runner.labels") {
		t.Fatalf("blank label: %v", err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("runner:\n  labels:\n    - host=mybox\n    - local\n    - location=local\n    - os=linux\n    - pool=prod\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(path); err != nil {
		t.Fatalf("granted-fact labels refused: %v", err)
	}
	ignored, err := IgnoredRunnerLabels(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, label := range ignored {
		got = append(got, fmt.Sprintf("%d:%s", label.Line, label.Label))
	}
	if strings.Join(got, ",") != "4:local,5:location=local,7:pool=prod" || !strings.Contains(ignored[0].String(), path) || !strings.Contains(ignored[0].String(), "has no effect") {
		t.Fatalf("ignored = %v", ignored)
	}
}

func TestErrorsDoNotEchoTokens(t *testing.T) {
	for _, raw := range []string{"profiles: {p: {controller: {url: [secret-token], token: secret-token}}}", "profiles: {p: {controller: {url: secret-token, token: secret-token}}}", "profiles: {p: {controller: {token: {secret-token: x}}}}"} {
		_, err := Decode("machine.yaml", []byte(raw))
		if err == nil {
			t.Fatal("accepted invalid config")
		}
		if strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("secret leaked: %v", err)
		}
	}
}

func TestReadConfigPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := fssecure.WriteFile(path, []byte("run: {submit_env_allow: []}")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConfig(path); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(path, link); err != nil {
		t.Skip(err)
	}
	if _, err := ReadConfig(link); err == nil {
		t.Fatal("followed symlink")
	}
}

func TestSemanticErrorsRetainLocations(t *testing.T) {
	_, err := Decode("machine.yaml", []byte("profiles:\n  company.prod:\n    controller:\n      url: bad\n"))
	if err == nil || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("wrong location: %v", err)
	}
	_, err = Decode("machine.yaml", []byte("runner:\n  lease: &lease 1m\n  heartbeat: *lease\n"))
	if err == nil || !strings.Contains(err.Error(), "heartbeat") {
		t.Fatalf("alias escaped semantic validation: %v", err)
	}
}

func TestSemanticErrorsLocatePresentMergeSource(t *testing.T) {
	_, err := Decode("machine.yaml", []byte("runner:\n  <<:\n    - {}\n    - max_concurrent: 0\n"))
	if err == nil || !strings.Contains(err.Error(), "runner.max_concurrent") || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("merge error must name the field's defining source: %v", err)
	}
}

func TestConfigAliasesAndMergesRemainStrict(t *testing.T) {
	raw := []byte("profiles:\n  prod: &base\n    controller: {url: https://example.com}\n  lab: {<<: *base}\n")
	cfg, err := Decode("machine.yaml", raw)
	if err != nil || cfg.Profiles["lab"].Controller.URL != "https://example.com" {
		t.Fatalf("merge: %+v %v", cfg, err)
	}
	for _, raw := range []string{"runner: &loop {repos: [*loop]}", "runner: {<<: {gitcache: wrong}}", "profiles: {p: {controller: {url: [secret-token}}}"} {
		_, err := Decode("machine.yaml", []byte(raw))
		if err == nil || strings.Contains(err.Error(), "secret-token") {
			t.Fatalf("bad refusal: %v", err)
		}
	}
}

func TestAliasValidationUsesEachDestinationSchema(t *testing.T) {
	_, err := Decode("machine.yaml", []byte("profiles: {p: {controller: &connection {url: https://example.com}}}\nrunner: *connection\n"))
	if err == nil || !strings.Contains(err.Error(), "runner.url") || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("alias bypassed runner schema: %v", err)
	}
}

func TestTypedMachineValidationMatchesDecode(t *testing.T) {
	zero := 0
	cfg := Config{Runner: &RunnerConfig{MaxConcurrent: &zero}}
	if err := ValidateConfig(cfg); err == nil {
		t.Fatal("typed validation accepted zero")
	}
	for _, raw := range []string{"NaNGB", "+InfGB", "1e99GB", "-1", ""} {
		if _, err := ParseByteSize(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, raw := range []string{"NaN", "Inf", "0%", "101%", "-1gb", "1e99gb"} {
		if _, err := ParseBudget(raw); err == nil {
			t.Errorf("accepted budget %q", raw)
		}
	}
}

func FuzzUnknownProfileFieldsKeepValuesPrivate(f *testing.F) {
	f.Add([]byte("private-profile-value"))
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) == 0 || len(input) > 256 {
			return
		}
		value := "private-" + hex.EncodeToString(input)
		for _, key := range []string{"state", "secrets", "logs", "cache", "mirror_local"} {
			_, err := Decode("machine.yaml", []byte("profiles: {company.prod: {"+key+": {token: "+value+"}}}"))
			var field *FieldError
			if !errors.As(err, &field) || field.Key != "profiles.company.prod."+key || field.Line != 1 || field.Problem != "unknown key" || strings.Contains(err.Error(), value) {
				t.Fatalf("unknown-field diagnostic lost its location or privacy: %v", err)
			}
		}
	})
}

func TestRejectRemovedAdmissionAdvisor(t *testing.T) {
	for _, raw := range []string{"admission: {mode: jev}", "admission: {jev: {}}"} {
		if _, err := Decode("machine.yaml", []byte(raw)); err == nil {
			t.Fatalf("accepted removed admission policy: %s", raw)
		}
	}
}

func TestProfileAdminTokenStaysPrivateAndPaired(t *testing.T) {
	cfg, err := Decode("machine.yaml", []byte(`profiles: {prod: {controller: {url: https://example.com, token: member-secret, admin_token: admin-secret, admin_expires_at: 2026-11-16T10:00:00Z}}}`))
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Profiles["prod"].Controller
	if c.AdminToken == nil || *c.AdminToken != "admin-secret" || c.AdminExpiresAt == nil || !c.AdminExpiresAt.Equal(time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("admin token not decoded: %+v", c)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret") || !strings.Contains(string(encoded), `"admin_expires_at":"2026-11-16T10:00:00Z"`) {
		t.Fatalf("JSON = %s, want the expiry without either token", encoded)
	}
	for _, raw := range []string{
		`profiles: {prod: {controller: {url: https://example.com, token: t, admin_token: admin-secret}}}`,
		`profiles: {prod: {controller: {url: https://example.com, token: t, admin_expires_at: 2026-11-16T10:00:00Z}}}`,
	} {
		if _, err := Decode("machine.yaml", []byte(raw)); err == nil || strings.Contains(err.Error(), "admin-secret") {
			t.Fatalf("unpaired admin token decoded or echoed: %v", err)
		}
	}
}

func TestClassicAdmissionModeNamesItsReplacement(t *testing.T) {
	_, err := Decode("config.yaml", []byte("admission:\n  budget: 50%\n  mode: classic\n"))
	var field *FieldError
	if !errors.As(err, &field) || field.File != "config.yaml" || field.Key != "admission.mode" || field.Line != 3 {
		t.Fatalf("classic mode diagnostic = %v", err)
	}
	for _, want := range []string{"classic was removed", "auto", "sparkwing docs migrations"} {
		if !strings.Contains(field.Problem, want) {
			t.Fatalf("classic mode diagnostic %q does not say %q", field.Problem, want)
		}
	}
}

func TestRefusedMachineSettingNamesTheTermAtFault(t *testing.T) {
	for _, tc := range []struct{ raw, key, want string }{
		{"admission: {budget: '50%,lots'}", "admission.budget", `"lots" is not a core count`},
		{"cache: {max_bytes: 10 gigs}", "cache.max_bytes", `"10 gigs"`},
		{"runner: {repos: [github.com/acme/*, 'https://bot:hunter2@github.com/acme/ci']}", "runner.repos", "entry 2"},
		{"admission: {custom: {class_weight: {urgent: 5}}}", "admission.custom.class_weight.urgent", "critical, interactive, normal, batch"},
		{"admission: {custom: {backfill_delay: {urgent: 5s}}}", "admission.custom.backfill_delay.urgent", "critical, interactive, normal, batch"},
	} {
		_, err := Decode("config.yaml", []byte(tc.raw))
		var field *FieldError
		if !errors.As(err, &field) || field.Key != tc.key || !strings.Contains(field.Problem, tc.want) {
			t.Errorf("%s: refusal = %v, want %s with %s", tc.raw, err, tc.key, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("refusal echoed a credential: %v", err)
		}
	}
}

func TestRemovedKeysNameTheirReplacement(t *testing.T) {
	for _, tc := range []struct{ raw, key, want string }{
		{"profiles:\n  far:\n    controller: {url: https://ci.example.com}\n    default: true\n", "profiles.far.default", "pass --profile NAME on each command"},
		{"run:\n  routing:\n    route: cloud\n", "run.routing.route", "--route burst"},
	} {
		_, err := Decode("config.yaml", []byte(tc.raw))
		var field *FieldError
		if !errors.As(err, &field) || field.Key != tc.key || !strings.Contains(field.Problem, "was removed") ||
			!strings.Contains(field.Problem, tc.want) || !strings.Contains(field.Problem, "sparkwing docs migrations") {
			t.Fatalf("%s: removed key diagnostic = %v", tc.key, err)
		}
	}
}
