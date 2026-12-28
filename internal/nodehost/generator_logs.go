package nodehost

import (
	"encoding/json"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

const generatorFailureMessage = "generator failed (details withheld: secret declarations unavailable)"

type declarationProcess interface {
	gateDeclarations()
	releaseDeclarations(runspec.Spec, nodewire.EvalResult) error
}

func (s *protocolSession) gateDeclarations() {
	if s.cfg.output != nil {
		s.cfg.output.gate()
	}
}

func (s *protocolSession) releaseDeclarations(spec runspec.Spec, result nodewire.EvalResult) error {
	if s.cfg.output == nil || s.cfg.Masks == nil {
		return executorError(hosterr.Internal, "generator output requires host masking")
	}
	if result.Error != nil || !result.DeclarationsKnown {
		return executorError(apierr.SDKError, generatorFailureMessage)
	}
	projection, err := generatorRegistration(spec, result.Arguments)
	if err != nil {
		return err
	}
	for _, value := range projection.Values {
		if err := s.cfg.Masks.registerValue(value); err != nil {
			return err
		}
	}
	// safety: the evaluation's context can end before the last partial line is stored.
	return s.cfg.output.release(s.logCtx)
}

// safety: a process that cannot hold its output would store generated secrets before they are masked.
func generatorGate(process ExecutorProcess) (declarationProcess, error) {
	if tracked, ok := process.(*computingProcess); ok {
		process = tracked.ExecutorProcess
	}
	gate, ok := process.(declarationProcess)
	if !ok {
		return nil, executorError(hosterr.Internal, "this process cannot hold generator output for masking")
	}
	return gate, nil
}

func finishGeneratorLogs(gate declarationProcess, accepted AcceptedRun, result nodewire.EvalResult) error {
	var spec runspec.Spec
	if json.Unmarshal(accepted.Spec, &spec) != nil {
		return executorError(hosterr.SpecDrift, "generator masking requires accepted inputs")
	}
	return gate.releaseDeclarations(spec, result)
}

func generatorRegistration(spec runspec.Spec, arguments []nodewire.ArgumentDescription) (runspec.SecretRegistration, error) {
	return runspec.GeneratedRegistration(spec.Request.Request, spec.Resolved, arguments)
}
