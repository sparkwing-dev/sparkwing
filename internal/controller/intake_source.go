package controller

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/envredact"
	"github.com/sparkwing-dev/sparkwing/internal/githubapp"
	"github.com/sparkwing-dev/sparkwing/internal/routepolicy"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type (
	verifiedIntakeSourceKey struct{}
	verifiedIntakeSource    struct {
		location   runspec.SourceLocation
		repository runspec.Repository
	}
)

func (s *Server) resolveIntakeSource(ctx context.Context, team string, request *runspec.Request) error {
	if request.Lineage.RetryOf != "" {
		return nil
	}
	remote := request.Source.Location.RemoteURL
	if remote == "" {
		if request.Git.Repository.Key == "" {
			return invalidEngineBody("source.location.remote_url is required to resolve repository identity")
		}
		display, err := s.keyedRepositoryDisplay(ctx, team, *request)
		if err != nil {
			return err
		}
		return sealDerivedDisplay(&request.Git.Repository, display)
	}
	parsed, err := parseIntakeRemote(remote)
	if err != nil {
		return err
	}
	display, err := sourceurl.Identity(remote)
	if err != nil {
		return invalidEngineBody("source repository identity is invalid")
	}
	input := runspec.RepoInput{RemoteURL: remote, Display: display}
	if strings.EqualFold(parsed.Hostname(), "github.com") {
		slug := strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git")
		repo, valid := store.ParseGitHubRepo(slug)
		if !valid || parsed.Port() != "" {
			return invalidEngineBody("GitHub source must name owner/repository")
		}
		id, err := s.intakeGitHubRepositoryID(ctx, team, repo.Slug(), request.Git.Repository.Key)
		if err != nil {
			return err
		}
		input.GitHubRepositoryID = runspec.Optional[int64]{Set: true, Value: id}
	}
	canonical, err := runspec.CanonicalRepository(input)
	if err != nil {
		return invalidEngineBody("source repository identity is invalid")
	}
	if key := request.Git.Repository.Key; key != "" && key != canonical.Key {
		return hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "source does not match repository identity")
	}
	request.Git.Repository = canonical
	return nil
}

func sealDerivedDisplay(repository *runspec.Repository, display string) error {
	if supplied := repository.Display; supplied != "" && !strings.EqualFold(supplied, display) {
		return hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "source repository display does not match its identity")
	}
	repository.Display = display
	return nil
}

// safety: a keyed request without a remote URL takes its display from the key, never from the caller;
// only a published local record, which no claimant can take, keeps its own label.
func (s *Server) keyedRepositoryDisplay(ctx context.Context, team string, request runspec.Request) (string, error) {
	key := string(request.Git.Repository.Key)
	switch {
	case strings.HasPrefix(key, "gh:"):
		display, err := s.githubAppRepositoryDisplay(ctx, team, strings.TrimPrefix(key, "gh:"))
		if errors.Is(err, errUncoveredGitHubRepository) {
			return key, nil
		}
		return display, err
	case strings.HasPrefix(key, "git:"):
		if runspec.ValidateRepoUse(runspec.RepoKey(key), runspec.RepoAccessRule) != nil {
			return "", invalidEngineBody("invalid git repository key")
		}
		return strings.TrimPrefix(key, "git:"), nil
	case strings.HasPrefix(key, "local:"):
		if request.Mode == runspec.IntakePublish {
			return request.Git.Repository.Display, nil
		}
		if checkout := request.Source.Location.LocalCheckout; checkout != "" {
			local, err := runspec.CanonicalRepository(runspec.RepoInput{AbsolutePath: checkout})
			if err == nil && local.Key == request.Git.Repository.Key {
				return local.Display, nil
			}
		}
		return key, nil
	}
	return "", invalidEngineBody("unknown repository key")
}

// selectFetchedSource returns the GitHub repository the controller itself
// fetches a top-level run's code from through the team's App installation,
// proven by source selection: the App resolves the run's branch or tag
// (unqualified or qualified) to its head, reads that commit's configuration
// and resolves any configured source pin. A request that names no commit, as
// the console's does, adopts that selection, so admission and proof describe
// the same source; one that names commits must match it exactly. Its name is
// the owner/name the selector's App lookup reported. It is zero when the
// submitter supplies the code (an upload, a working tree, a local checkout or
// --runner here), names a commit no branch
// head selects (GitHub may serve it from a fork) or a pull request ref, or
// when selection disagrees with the request.
func (s *Server) selectFetchedSource(ctx context.Context, request *runspec.Request, selectSource func(context.Context, *runspec.Request) (runspec.Git, runspec.Source, error)) (store.FetchedRepository, error) {
	here := request.Options.Runner.Set && request.Options.Runner.Value.Kind == runspec.RunnerHere
	if s.githubApp == nil || request.Lineage.ParentRunID != "" || !request.Source.FetchedFromRemote() || here {
		return store.FetchedRepository{}, nil
	}
	key, ok := strings.CutPrefix(string(request.Git.Repository.Key), "gh:")
	if !ok {
		return store.FetchedRepository{}, nil
	}
	id, err := strconv.ParseInt(key, 10, 64)
	if err != nil {
		return store.FetchedRepository{}, nil
	}
	ref := request.Git.Ref
	_, originBranch := runspec.OriginTrackingBranch(ref)
	if ref == "" || runspec.IsCommitID(ref) || strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/") && !originBranch {
		return store.FetchedRepository{}, nil
	}
	probe := *request
	probe.Git.SHA, probe.Source.Ref, probe.Source.RequestedRef = "", "", ""
	probe.Concurrency = nil
	git, selected, err := selectSource(ctx, &probe)
	fetched := store.FetchedRepository{ID: id, Name: git.RepositoryName.Value}
	// safety: the head the App resolved is claimed when the code ran there.
	if strings.EqualFold(selected.Ref, git.SHA) && (strings.HasPrefix(git.Ref, "refs/heads/") || strings.HasPrefix(git.Ref, "refs/tags/")) {
		fetched.Ref, fetched.SHA = git.Ref, git.SHA
	}
	if request.Git.SHA == "" {
		if err != nil {
			return store.FetchedRepository{}, err
		}
		git.Ref = request.Git.Ref
		request.Git, request.Source = git, selected
		request.Concurrency = probe.Concurrency
		request.Options.Requires = probe.Options.Requires
		return fetched, nil
	}
	if err != nil || !strings.EqualFold(git.SHA, request.Git.SHA) || request.Source.Ref != "" && !strings.EqualFold(selected.Ref, request.Source.Ref) {
		return store.FetchedRepository{}, nil
	}
	request.Options.Requires = probe.Options.Requires
	return fetched, nil
}

// qualifyFetchedRef names the one branch or tag an unqualified ref resolved to
// at the selected commit, so the OIDC ref claim is exact. It leaves the ref
// alone when neither or both resolve there.
func qualifyFetchedRef(ctx context.Context, git runspec.Git, resolve func(context.Context, string) (string, error)) (runspec.Git, error) {
	if git.Ref == "" || git.Ref == "HEAD" || runspec.IsCommitID(git.Ref) || strings.HasPrefix(git.Ref, "refs/") || strings.HasPrefix(git.Ref, "origin/") {
		return git, nil
	}
	var matches []string
	for _, candidate := range []string{"refs/heads/" + git.Ref, "refs/tags/" + git.Ref} {
		sha, err := resolve(ctx, candidate)
		if err != nil {
			return git, err
		}
		if sha != "" && strings.EqualFold(sha, git.SHA) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 1 {
		git.Ref = matches[0]
	}
	return git, nil
}

// appSourceSelector selects a remote run's source the way a schedule fire
// does: refs resolve, and configuration is read, through the team's App.
func (s *Server) appSourceSelector(team store.Team) func(context.Context, *runspec.Request) (runspec.Git, runspec.Source, error) {
	return func(ctx context.Context, request *runspec.Request) (runspec.Git, runspec.Source, error) {
		access := &intakeRevisionAccess{server: s, team: team}
		spec := source.Spec{RepoKey: string(request.Git.Repository.Key), RemoteURL: request.Source.Location.RemoteURL}
		installation, repository, err := access.githubAppRepository(ctx, spec)
		if err != nil {
			return runspec.Git{}, runspec.Source{}, err
		}
		repo, _ := store.ParseGitHubRepo(repository.FullName)
		read := func(ctx context.Context, sha, name string) ([]byte, bool, error) {
			return s.githubApp.client.FileAtCommit(ctx, installation.InstallationID, repository.ID, repo.Owner, repo.Name, sha, name)
		}
		git, selected, config, err := s.selectIntakeSource(ctx, team, request, read)
		if err != nil {
			return git, selected, err
		}
		git.RepositoryName = runspec.Optional[string]{Set: true, Value: repository.FullName}
		git, err = qualifyFetchedRef(ctx, git, access.resolveGitHubAppRef(spec))
		branch, named := strings.CutPrefix(git.Ref, "refs/heads/")
		if !named {
			branch, _ = runspec.OriginTrackingBranch(git.Ref)
		}
		request.Concurrency = source.RunGroup(config.CancellationFor(request.Pipeline), git.Repository.Key, branch)
		return git, selected, err
	}
}

var errUncoveredGitHubRepository = errors.New("no GitHub App installation of this team covers the repository")

func (s *Server) githubAppRepositoryDisplay(ctx context.Context, team, rawID string) (string, error) {
	refused := errUncoveredGitHubRepository
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 || s.githubApp == nil || s.operator == nil {
		return "", refused
	}
	tenant, err := s.tenantForTeam(ctx, store.Team(team))
	if err != nil {
		return "", engineLookupError(err)
	}
	installations, err := tenant.GitHubAppInstallations(ctx)
	if err != nil {
		return "", err
	}
	for _, installation := range installations {
		if installation.Suspended {
			continue
		}
		repositories, err := s.githubApp.client.InstallationRepositories(ctx, installation.InstallationID)
		if err != nil {
			return "", errors.Join(&apierr.Error{Code: hosterr.Unavailable, Message: "GitHub source identity could not be verified"}, err)
		}
		for _, repository := range repositories {
			if canonical, valid := store.ParseGitHubRepo(repository.FullName); valid && repository.ID == id {
				return canonical.Slug(), nil
			}
		}
	}
	return "", refused
}

func (s *Server) intakeGitHubRepositoryID(ctx context.Context, team, slug string, supplied runspec.RepoKey) (int64, error) {
	if team == "" || s.operator == nil {
		return 0, routepolicy.MissingEndpointPolicy()
	}
	if s.githubApp != nil {
		tenant, err := s.tenantForTeam(ctx, store.Team(team))
		if err != nil {
			return 0, engineLookupError(err)
		}
		_, repo, err := s.resolveGitHubAppRepository(ctx, tenant, slug)
		if errors.Is(err, store.ErrNotFound) {
			return 0, hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "GitHub installation does not cover the source repository")
		}
		if err != nil {
			return 0, errors.Join(&apierr.Error{Code: hosterr.Unavailable, Message: "GitHub source identity could not be verified"}, err)
		}
		return repo.ID, nil
	}
	repository := ""
	if strings.HasPrefix(string(supplied), "gh:") {
		repository = string(supplied)
	}
	credential, err := s.intakeStoredCredential(ctx, store.Team(team), repository, "github.com", store.GitCredentialHTTPS)
	if err != nil {
		return 0, err
	}
	token := ""
	if credential.Kind == store.GitCredentialHTTPS {
		token = credential.Secret
	}
	id, err := githubapp.RepositoryID(ctx, "https://github.com/"+slug, token)
	if err != nil {
		return 0, err
	}
	if repository != "" && repository != "gh:"+strconv.FormatInt(id, 10) {
		return 0, hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "source does not match repository identity")
	}
	return id, nil
}

func parseIntakeRemote(remote string) (*url.URL, error) {
	parsedRemote := remote
	if !strings.Contains(parsedRemote, "://") {
		if host, path, found := strings.Cut(parsedRemote, ":"); found {
			parsedRemote = "ssh://" + host + "/" + path
		}
	}
	parsed, err := url.Parse(parsedRemote)
	if err != nil || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" ||
		parsed.Scheme != "https" && parsed.Scheme != "http" && parsed.Scheme != "ssh" && parsed.Scheme != "git" {
		return nil, invalidEngineBody("source remote must be a credential-free repository URL")
	}
	if err := envredact.ValidateSourceReference(parsedRemote); err != nil {
		return nil, invalidEngineBody(err.Error())
	}
	return parsed, nil
}

// ResolveScheduleRepository uses the same server-owned source identity lookup as run intake.
func (s *Server) ResolveScheduleRepository(ctx context.Context, team store.Team, remote string) (runspec.Repository, error) {
	request := runspec.Request{Source: runspec.Source{Location: runspec.SourceLocation{RemoteURL: remote}}}
	err := s.resolveIntakeSource(ctx, string(team), &request)
	return request.Git.Repository, err
}

func (s *Server) handleResolveRepository(w http.ResponseWriter, r *http.Request, a capability.Authorized) error {
	var body controllerwire.RepositoryResolveRequest
	if err := decodeEngineRequest(r, &body); err != nil {
		return err
	}
	if body.RemoteURL == "" {
		return invalidEngineBody("remote_url is required")
	}
	request := runspec.Request{Source: runspec.Source{Location: runspec.SourceLocation{RemoteURL: body.RemoteURL}}}
	if err := s.resolveIntakeSource(r.Context(), a.Target.Team, &request); err != nil {
		return err
	}
	repository := request.Git.Repository
	if !capability.RepositoryAllowed(a.Principal.Capability.Repositories, capability.RepositoryIdentity{Key: string(repository.Key), Display: repository.Display}) {
		return hosterr.Authorization(hosterr.ReasonRepositoryUnauthorized, "repository is outside the credential scope")
	}
	writeJSON(w, http.StatusOK, repository)
	return nil
}
