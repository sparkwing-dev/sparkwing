package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/clisurface"
	"github.com/sparkwing-dev/sparkwing/internal/controller/client"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/nodehost"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/userconfig"
	"github.com/sparkwing-dev/sparkwing/pkg/color"
)

type triggerFlags struct {
	pipeline                                    string
	profile                                     string
	detach                                      bool
	workingTree                                 bool
	trusted                                     bool
	wantHelp                                    bool
	runner                                      string
	reason                                      string
	agent                                       string
	passthrough                                 []string
	resume, ref, forBranch, pipelineRef, output string
}

func triggerFlagsFromInvocation(inv clisurface.Invocation) (triggerFlags, error) {
	flags := triggerFlags{
		pipeline: inv.Pipeline, profile: inv.Value("profile"), detach: inv.Bool("detach"),
		workingTree: inv.Bool("working-tree"), trusted: inv.Bool("trusted"), wantHelp: inv.Help(),
		runner: inv.Value("runner"),
		reason: inv.Value("reason"), passthrough: inv.Args, resume: inv.Value("resume"),
		ref: inv.Value("ref"), forBranch: inv.Value("for-branch"), pipelineRef: inv.Value("pipeline-ref"), output: inv.Output(color.IsInteractiveStdout()),
	}
	if !flags.wantHelp && flags.resume == "" {
		if err := errors.Join(checkHereFlags(flags), checkTrustedFlags(flags)); err != nil {
			return triggerFlags{}, &clisurface.UsageError{Path: inv.Command.Path, Message: err.Error()}
		}
		agent, err := resolveRunAgent(inv.Value("agent"), inv.Has("agent"), os.Getenv)
		if err != nil {
			return triggerFlags{}, &clisurface.UsageError{Path: inv.Command.Path, Message: err.Error()}
		}
		flags.agent = agent
	}
	return flags, nil
}

func runPipelineTrigger(inv clisurface.Invocation) error {
	ctx, stop, _ := interruptContext()
	defer stop()
	return runTriggerCommand(ctx, inv, os.Stdout, prepareNativeTrigger, controllerOptions)
}

func runTriggerCommand(ctx context.Context, inv clisurface.Invocation, out io.Writer, prepare func(context.Context, triggerFlags) (controllerwire.CreateRunRequest, error), connect func(context.Context, string) (client.EngineOptions, func(), error)) error {
	flags, err := triggerFlagsFromInvocation(inv)
	if err != nil {
		return err
	}
	if flags.wantHelp {
		return writeCommandHelp(cmdPipelineTrigger, out, flags.output)
	}
	if flags.resume != "" {
		return runHereResumeCommand(ctx, flags, out, connect, client.NewEngineClient,
			func(ctx context.Context, options client.EngineOptions, run string) (nodehost.RunCompletion, error) {
				if err := ensureHereAdmission(ctx); err != nil {
					return nodehost.RunCompletion{}, err
				}
				return resumeAttachedHereRun(ctx, options, run, defaultHereDependencies(flags.output))
			})
	}
	if flags.trusted {
		if flags.runner, err = trustedRunnerForProfile(ctx, flags.profile); err != nil {
			return err
		}
	}
	request, err := prepare(ctx, flags)
	if err != nil {
		return err
	}
	if request.Request.Options.Runner.Set && request.Request.Options.Runner.Value.Kind == runspec.RunnerHere {
		if err := ensureHereAdmission(ctx); err != nil {
			return err
		}
	}
	options, closeTransport, err := connect(ctx, flags.profile)
	if err != nil {
		return err
	}
	defer closeTransport()
	controller, err := client.NewEngineClient(options)
	if err != nil {
		return err
	}
	credential, err := localRunnerCredential(options.URL)
	if err != nil {
		return err
	}
	request.OriginMachine = capability.HereProof(credential, request.IdempotencyKey, time.Now())
	return submitTriggeredRun(ctx, request, flags.detach, flags.output, out, triggerSubmission{
		Controller: controller,
		here: func(ctx context.Context, response controllerwire.CreateRunResponse) error {
			return handoffHereRun(ctx, options, response, defaultHereDependencies(flags.output))
		},
		follow: func(ctx context.Context, run string) (string, error) {
			return followTriggeredControllerRun(ctx, options, run, flags.output, out)
		},
	})
}

func followTriggeredControllerRun(ctx context.Context, options client.EngineOptions, run, format string, out io.Writer) (string, error) {
	followErr := followControllerRunLogs(ctx, options, run, format, out, os.Stderr, waitStatusPoll, false, false)
	reader, err := client.NewRunReader(options)
	if err != nil {
		return "", errors.Join(followErr, err)
	}
	outcome, err := triggeredRunOutcome(ctx, reader, run, os.Stderr)
	return outcome, errors.Join(followErr, err)
}

func trustedRunnerForProfile(ctx context.Context, profileName string) (string, error) {
	profile, err := resolveProfileFlag(profileName)
	if err != nil {
		return "", err
	}
	if profile == nil {
		return "", errors.New("--trusted requires --profile")
	}
	path, err := agentConfigPath("")
	if err != nil {
		return "", err
	}
	checkout, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return trustedRunner(ctx, profile.ControllerURL(), path, checkout)
}

func localRunnerCredential(controllerURL string) (string, error) {
	path, err := agentConfigPath("")
	if err != nil {
		return "", err
	}
	section, err := userconfig.Node(path, userconfig.Runner)
	if err != nil || section == nil {
		return "", err
	}
	var runner userconfig.RunnerConfig
	if err := section.Decode(&runner); err != nil {
		return "", err
	}
	if runner.Controller == nil || runner.CredentialsDir == nil || strings.TrimRight(*runner.Controller, "/") != strings.TrimRight(controllerURL, "/") {
		return "", nil
	}
	bearer, err := os.ReadFile(filepath.Join(*runner.CredentialsDir, "agent-token"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(bearer)), err
}
