package controller

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/githubapp"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/settings"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// resolveChildRevisions keeps a same-repository child at its parent's revision,
// or pins the child to a branch the controller resolves.
func (s *Server) resolveChildRevisions(ctx context.Context, engine *EngineController, a capability.Authorized, request *runspec.Request) error {
	if request.Lineage.ParentRunID == "" {
		return nil
	}
	if a.Target.RunID != request.Lineage.ParentRunID || a.Target.NodeID != request.Lineage.ParentJobID {
		return hosterr.Authorization(hosterr.ReasonBinding, "child source requires its live parent job")
	}
	tenant, err := engine.runTransactions(ctx, a.Target.Team)
	if err != nil {
		return err
	}
	parent, err := tenant.ReadRun(ctx, a.Target.RunID)
	if err != nil {
		return engineLookupError(err)
	}
	from := parent.Request.Request
	if !a.Principal.Capability.AllowsChild(request.Pipeline, string(request.Git.Repository.Key)) {
		return hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "child source is outside the parent claim's declared children; declare it on the parent job with StartsChildren (TypeScript: startsChildren), or StartsChildrenIn for another repository")
	}
	sameRepository := request.Git.Repository.Key == from.Git.Repository.Key
	if request.Git.SHA != "" {
		// safety: in another repository a caller-chosen commit could be any fetchable head, fork pulls included.
		if !sameRepository || request.Git.SHA != from.Git.SHA || request.Git.Ref != from.Git.Ref || request.Source.Ref != from.Source.Ref {
			return hosterr.Authorization(hosterr.ReasonBinding, "a child runs its parent's revision or a branch the controller resolves")
		}
		request.Source.UncommittedChanges = from.Source.UncommittedChanges
		return nil
	}
	if request.Git.Ref == "" {
		return invalidEngineBody("fresh child source requires a branch")
	}
	request.Source.WorkingTree, request.Source.CommittedCheckout = false, true
	request.Source.BundleDigest = runspec.Optional[string]{}
	if sameRepository {
		// safety: intake refuses another location for the same repository, so the branch
		// resolves where the parent fetched and never at a requested address.
		request.Source.Location = from.Source.Location
	}
	git, code, _, err := s.selectIntakeSource(ctx, store.Team(a.Target.Team), request, nil)
	if err != nil {
		return err
	}
	request.Git, request.Source = git, code
	return nil
}

func (s *Server) selectIntakeSource(ctx context.Context, team store.Team, request *runspec.Request, read func(context.Context, string, string) ([]byte, bool, error)) (runspec.Git, runspec.Source, *projectconfig.Config, error) {
	spec := source.Spec{RepoKey: string(request.Git.Repository.Key), RemoteURL: request.Source.Location.RemoteURL, LocalCheckout: request.Source.Location.LocalCheckout}
	access := &intakeRevisionAccess{server: s, team: team}
	options := source.Options{Access: access, Base: procenv.Base{Ambient: os.Environ(), Masker: requestMasker(ctx)}, ReadFile: read, LookupHost: s.sourceLookup}
	if spec.LocalCheckout != "" || s.dashboard != nil && s.dashboard.Local {
		options.Base.Local, options.Base.Captured, options.GitAccess = true, os.Environ(), source.GitAccessOwner
	}
	if read != nil && s.githubApp != nil && strings.HasPrefix(spec.RepoKey, "gh:") {
		options.ResolveRef = access.resolveGitHubAppRef(spec)
	}
	git, code, config, err := source.Select(ctx, spec, request.Pipeline, request.Git, request.Source, "", options)

	if err == nil && config != nil {
		directory := request.Source.Location.PipelineDir
		if directory == "" {
			directory = ".sparkwing"
		}
		request.Options.Requires, err = settings.PlanningRequirements(config.Raw, path.Join(directory, projectconfig.Filename), request.Pipeline, request.Options)
	}
	return git, code, config.Project(), err
}

type intakeRevisionAccess struct {
	server *Server
	team   store.Team
}

// resolveGitHubAppRef resolves a ref of the repository to its commit through
// the team's App installation, or "" when the repository has no such ref.
func (a *intakeRevisionAccess) resolveGitHubAppRef(spec source.Spec) func(context.Context, string) (string, error) {
	return func(ctx context.Context, ref string) (string, error) {
		installation, repository, err := a.githubAppRepository(ctx, spec)
		if err != nil {
			return "", err
		}
		repo, _ := store.ParseGitHubRepo(repository.FullName)
		sha, err := a.server.githubApp.client.ResolveCommit(ctx, installation.InstallationID, repo.Owner, repo.Name, ref)
		if errors.Is(err, githubapp.ErrRefNotFound) {
			return "", nil
		}
		return sha, err
	}
}

func (a *intakeRevisionAccess) GitCredential(ctx context.Context, spec source.Spec) (source.Credential, error) {
	s := a.server
	if s.operator == nil {
		return source.Credential{}, routepolicy.MissingEndpointPolicy()
	}
	host, err := sourceurl.Host(spec.RemoteURL)
	if err != nil {
		return source.Credential{}, err
	}
	if host == "github.com" && s.githubApp != nil {
		installation, repository, err := a.githubAppRepository(ctx, spec)
		if err != nil {
			return source.Credential{}, err
		}
		token, err := s.githubApp.client.InstallationTokenByIDs(ctx, installation.InstallationID, []int64{repository.ID}, map[string]string{"contents": "read"})
		if err != nil {
			return source.Credential{}, err
		}
		if err := requestMasker(ctx).Register(token.Token); err != nil {
			return source.Credential{}, err
		}
		return source.Credential{Kind: "github_app", Host: host, Secret: token.Token}, nil
	}
	return s.intakeStoredCredential(ctx, a.team, spec.RepoKey, host, "")
}

func (a *intakeRevisionAccess) githubAppRepository(ctx context.Context, spec source.Spec) (store.GitHubAppInstallation, githubapp.Repository, error) {
	tenant, err := a.server.tenantForTeam(ctx, a.team)
	if err != nil {
		return store.GitHubAppInstallation{}, githubapp.Repository{}, err
	}
	display, err := sourceurl.Identity(spec.RemoteURL)
	if err != nil {
		return store.GitHubAppInstallation{}, githubapp.Repository{}, err
	}
	_, slug, _ := strings.Cut(display, "/")
	installation, repository, err := a.server.resolveGitHubAppRepository(ctx, tenant, strings.TrimSuffix(slug, ".git"))
	if err == nil && runspec.RepoKey(fmt.Sprintf("gh:%d", repository.ID)) != runspec.RepoKey(spec.RepoKey) {
		err = hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "source repository identity changed")
	}
	return installation, repository, err
}

func (s *Server) intakeStoredCredential(ctx context.Context, team store.Team, repository, host, kind string) (source.Credential, error) {
	tenant, err := s.tenantForTeam(ctx, team)
	if err != nil {
		return source.Credential{}, engineLookupError(err)
	}
	credential, err := tenant.GitCredentialForRepository(ctx, repository, host)
	if errors.Is(err, store.ErrNotFound) {
		return source.Credential{}, nil
	}
	if err != nil {
		return source.Credential{}, engineLookupError(err)
	}
	if credential.ConfirmedAt == nil || kind != "" && credential.Kind != kind {
		return source.Credential{}, nil
	}
	cipher, ok := s.secretsCipher.(BoundCipher)
	if !ok || cipher == nil {
		return source.Credential{}, &apierr.Error{Code: hosterr.Unavailable, Message: "source credential cipher is unavailable"}
	}
	plain, err := openSecret(cipher, gitCredentialBinding(credential), credential.Secret)
	if err != nil || plain == "" {
		return source.Credential{}, errors.Join(&apierr.Error{Code: hosterr.Unavailable, Message: "source credential could not be opened"}, err)
	}
	if err := requestMasker(ctx).Register(plain); err != nil {
		return source.Credential{}, err
	}
	return source.Credential{Kind: credential.Kind, Host: host, Username: credential.Username, Secret: plain, KnownHosts: credential.KnownHosts}, nil
}

func (*intakeRevisionAccess) BundleURL(context.Context, string) (string, error) {
	return "", errors.New("child revision lookup cannot read bundles")
}

// CoveredChildRepositories confirms App coverage independently of event subscriptions.
func (s *Server) CoveredChildRepositories(ctx context.Context, installations []store.GitHubAppInstallation) ([]string, error) {
	if s.githubApp == nil && len(installations) > 0 {
		return nil, s.githubAppUnavailable()
	}
	var keys []string
	for _, in := range installations {
		repositories, err := s.githubApp.client.InstallationRepositories(ctx, in.InstallationID)
		if err != nil {
			return nil, err
		}
		for _, repo := range repositories {
			if repo.ID > 0 && repo.Owner.ID == in.AccountID {
				keys = append(keys, fmt.Sprintf("gh:%d", repo.ID))
			}
		}
	}
	return keys, nil
}
