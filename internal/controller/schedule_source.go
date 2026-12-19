package controller

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/crons"
	"github.com/sparkwing-dev/sparkwing/internal/githubapp"
	"github.com/sparkwing-dev/sparkwing/internal/procenv"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/source"
	"github.com/sparkwing-dev/sparkwing/internal/sourceurl"
	"github.com/sparkwing-dev/sparkwing/internal/store"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

// ResolveScheduleSource derives checkout identity from stored schedule intent.
func (s *Server) ResolveScheduleSource(ctx context.Context, row store.CronSchedule, request runspec.Request) (runspec.Request, error) {
	if row.GitHubInstallationID != 0 && s.githubApp == nil {
		return request, s.githubAppUnavailable()
	}
	request.Version = 1
	request.Pipeline = row.Pipeline
	request.Mode = runspec.IntakeExecute
	request.Origin = runspec.OriginSchedule
	request.RequestedArgs = row.Effective().Args
	request.Concurrency = nil
	var localGit []string
	if row.Where != store.CronWhereLocal {
		request.Git.Ref = "refs/heads/" + strings.TrimPrefix(row.GitBranch, "refs/heads/")
	}
	if row.Where == store.CronWhereLocal {
		if !filepath.IsAbs(row.RepoPath) || request.Source.Location.LocalCheckout != row.RepoPath || request.Env.Digest == "" {
			return request, errors.New("local schedule inputs are unavailable")
		}
		repository, err := runspec.CanonicalRepository(runspec.RepoInput{AbsolutePath: row.RepoPath})
		if err != nil {
			return request, err
		}
		request.Git.Repository = repository
		if row.LockedRef == "" {
			env, err := procenv.Build(procenv.Git, procenv.Base{Local: true, Captured: os.Environ(), Masker: requestMasker(ctx)}, procenv.Runtime{})
			if err != nil {
				return request, err
			}
			localGit = slices.Collect(env.Values())
			branch, err := source.AttachedBranch(ctx, row.RepoPath, localGit)
			if err != nil {
				return request, err
			}
			request.Git.Ref = ""
			if branch != "" {
				request.Git.Ref = "refs/heads/" + branch
			}
		}
		if err := s.verifyPreparedSchedulePin(ctx, row, request); err != nil {
			return request, err
		}
	} else {
		request.Source.Location = runspec.SourceLocation{RemoteURL: row.RepoPath, PipelineDir: ".sparkwing"}
		if err := s.resolveIntakeSource(ctx, string(row.Team), &request); err != nil {
			return request, err
		}
	}
	request.Git.SHA = row.LockedRef
	var read func(context.Context, string, string) ([]byte, bool, error)
	if row.GitHubInstallationID != 0 && s.githubApp != nil {
		display, err := sourceurl.Identity(row.RepoPath)
		if err != nil {
			return request, err
		}
		_, slug, _ := strings.Cut(display, "/")
		repo, valid := store.ParseGitHubRepo(strings.TrimSuffix(slug, ".git"))
		if !valid {
			return request, errors.New("schedule GitHub repository is invalid")
		}
		read = func(ctx context.Context, sha, name string) ([]byte, bool, error) {
			return s.githubApp.client.FileAtCommit(ctx, row.GitHubInstallationID, row.GitHubRepositoryID, repo.Owner, repo.Name, sha, name)
		}
		repo.ID = row.GitHubRepositoryID
		if request.Placement, err = s.defaultBranchPlacement(row.GitHubInstallationID, repo)(ctx, row.Pipeline); err != nil {
			return request, err
		}
	}
	git, code, config, err := s.selectIntakeSource(ctx, row.Team, &request, read)
	if err != nil {
		return request, err
	}
	request.Git, request.Source = git, code
	if branch, ok := strings.CutPrefix(git.Ref, "refs/heads/"); ok && row.LockedRef == "" {
		request.Concurrency = source.RunGroup(config.CancellationFor(row.Pipeline), git.Repository.Key, branch)
		if request.Concurrency != nil && row.Where == store.CronWhereLocal {
			request.Concurrency.Repository, err = source.LocalGroupRepository(ctx, row.RepoPath, localGit, func(ctx context.Context, remote string) (runspec.Repository, error) {
				lookup := runspec.Request{Source: runspec.Source{Location: runspec.SourceLocation{RemoteURL: remote}}}
				err := s.resolveIntakeSource(ctx, string(row.Team), &lookup)
				return lookup.Git.Repository, err
			})
			if err != nil {
				return request, err
			}
		}
	}
	if row.Where != store.CronWhereLocal && s.githubApp != nil && strings.HasPrefix(string(request.Git.Repository.Key), "gh:") {
		repo, err := s.githubScheduleRepository(ctx, row)
		if err != nil {
			return request, err
		}
		if string(request.Git.Repository.Key) != "gh:"+strconv.FormatInt(repo.ID, 10) {
			return request, errors.New("GitHub resolved the schedule's repository to another id")
		}
		request.Git.DefaultBranch = runspec.Optional[string]{Set: true, Value: repo.DefaultBranch}
		request.Git.RepositoryName = runspec.Optional[string]{Set: true, Value: repo.FullName}
	}

	_, request.SourceCredentialVerified, err = s.verifyIntakeSourceCredential(ctx, row.Team, request)
	var unavailable *intakeCompareUnavailable
	if errors.As(err, &unavailable) {
		request.SourceUnverifiedReason = "Run is unverified because " + unavailable.Error()
		return request, nil
	}
	return request, err
}

// safety: one App lookup reports id, GitHub-cased owner/name and head branch together, so a
// schedule seals the repository name GitHub Actions would issue, not the stored URL's case.
func (s *Server) githubScheduleRepository(ctx context.Context, row store.CronSchedule) (githubapp.Repository, error) {
	tenant, err := s.tenantForTeam(ctx, row.Team)
	if err != nil {
		return githubapp.Repository{}, err
	}
	display, err := sourceurl.Identity(row.RepoPath)
	if err != nil {
		return githubapp.Repository{}, err
	}
	_, slug, _ := strings.Cut(display, "/")
	installation, repository, err := s.resolveGitHubAppRepository(ctx, tenant, strings.TrimSuffix(slug, ".git"))
	if err != nil {
		return githubapp.Repository{}, err
	}
	token, err := s.githubApp.client.InstallationTokenByIDs(ctx, installation.InstallationID, []int64{repository.ID}, map[string]string{"metadata": "read"})
	if err != nil {
		return githubapp.Repository{}, err
	}
	repo, err := s.githubApp.client.RepositoryByID(ctx, token.Token, repository.ID)
	if err != nil {
		return githubapp.Repository{}, err
	}
	if _, valid := store.ParseGitHubRepo(repo.FullName); repo.ID != repository.ID || !valid || repo.DefaultBranch == "" {
		return githubapp.Repository{}, errors.New("GitHub reported an incomplete repository identity or no default branch")
	}
	return repo, nil
}

func (s *Server) commitLocalSchedules(ctx context.Context, a capability.Authorized, root string, rows []store.CronSchedule, registration crons.LocalRegistration, replace bool) (crons.ArmReport, error) {
	tenant, err := s.tenantForTeam(ctx, store.Team(a.Target.Team))
	if err != nil {
		return crons.ArmReport{}, err
	}
	var requests []runspec.Request
	for _, row := range rows {
		request := runspec.Request{Env: registration.Environment, EnvironmentSource: runspec.EnvironmentCaptured, Source: runspec.Source{Location: runspec.SourceLocation{LocalCheckout: root, PipelineDir: ".sparkwing"}}}
		if pipeline := registration.Project.Registry().Find(row.Pipeline); pipeline != nil {
			request.Source.Entrypoint = pipeline.Entrypoint
		}
		request, err = s.ResolveScheduleSource(ctx, row, request)
		if err != nil {
			return crons.ArmReport{}, err
		}
		requests = append(requests, request)
	}
	ids, withdrawn, err := tenant.ReplaceAuthorizedLocalSchedules(ctx, a, root, rows, requests, replace)
	if err != nil {
		return crons.ArmReport{}, err
	}
	report := crons.ArmReport{Withdrawals: withdrawn, Withdrawn: len(withdrawn)}
	for _, id := range ids {
		row, err := tenant.GetCronSchedule(ctx, id)
		if err != nil {
			return crons.ArmReport{}, err
		}
		report.Schedules = append(report.Schedules, row)
	}
	return report, nil
}

var _ store.ScheduleSourcePolicy = (*Server)(nil)

var (
	_ scheduleWriter     = (*store.Tenant)(nil)
	_ scheduledRunWriter = (*store.Tenant)(nil)
	_ ConcurrencyStore   = (*store.Tenant)(nil)
)

func (s *Server) verifyPreparedSchedulePin(ctx context.Context, row store.CronSchedule, request runspec.Request) (err error) {
	identity, err := crons.PreparedPinIdentity(row.LockedBinary)
	if err != nil {
		return &apierr.Error{Code: apierr.PlanFailed, Message: "cannot read the pinned TypeScript entry: " + err.Error() + "; re-run `sparkwing schedules install` to pin it again"}
	}
	if identity == "" {
		return nil
	}
	environment, err := s.localScheduleEnvironments.Load(ctx, request.Env)
	if err != nil {
		return err
	}
	proof, err := s.proveScheduleEntry(ctx, row.RepoPath, row.Pipeline, environment)
	if proof.Release != nil {
		defer func() { err = errors.Join(err, proof.Release()) }()
	}
	if err != nil {
		return err
	}
	if proof.Identity != identity {
		return &apierr.Error{Code: apierr.PlanFailed, Message: "the pinned TypeScript pipeline source, installed dependencies or Node runtime changed; re-run `sparkwing schedules install` to pin it again, or use `sparkwing schedules set --schedule " + crons.DisplayName(row) + " --unpin` to follow the checkout"}
	}
	return nil
}
