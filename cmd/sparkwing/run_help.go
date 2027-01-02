package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/pkg/projectconfig"
)

func runSelectedHelp(dir, pipeline string, flags runFlags) error {
	identity, err := pipelineIdentityAt(dir, pipeline)
	if err != nil {
		return err
	}
	project, err := projectconfig.Load(filepath.Join(dir, projectconfig.Filename))
	if err != nil {
		return err
	}
	schema := runspec.PipelinePresentation{Name: identity.Name}
	if registered := project.Registry().Find(identity.Name); registered != nil {
		schema.Help = registered.Description
	}
	found, readErr := lastAcceptedFlags(context.Background(), identity.Name)
	problem := ""
	var stopped noLocalControllerError
	// safety: a stopped controller is a state, so help reports it and exits zero.
	if errors.As(readErr, &stopped) {
		problem, readErr = stopped.refusal.Message+"; "+stopped.refusal.Hint, nil
	} else if readErr != nil {
		problem = readErr.Error()
	}
	if found != nil {
		schema.Args = found.Flags
	}
	var text bytes.Buffer
	printPipelineHelp(&text, schema, found, problem)
	if err := writeHelpText(cmdRun, os.Stdout, flags.outputFormat, text.String()); err != nil {
		return err
	}
	return readErr
}
