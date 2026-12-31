package settings

// table defines the sources and resolution phase for settings owned here.
func table() []rule {
	return []rule{
		{Key: "profile", Sources: []Source{Flag, sourceRun, projectPipeline, Default}},
		{Key: "args", Sources: []Source{Flag, sourceRun, projectPipeline, projectDefaults, code, Default}},
		{Key: "guards", Sources: []Source{sourceRun, projectPipeline, projectDefaults, Default}},
		{Key: "requires", Sources: []Source{Flag, sourceRun, projectPipeline, projectDefaults, code, Default}},
		{Key: "prefers", Sources: []Source{Flag, sourceRun, projectPipeline, projectDefaults, code, Default}},
		{Key: "workers", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "output", Sources: []Source{Flag, Env, sourceRun, Default}},
		{Key: "admission_class", Sources: []Source{sourceRun, code, Default}},
		{Key: "priority", Sources: []Source{Flag, sourceRun, code, Default}},
		{Key: "debug.pause_timeout", Sources: []Source{sourceRun, machine, Default}},
		{Key: "runner", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "start_at", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "stop_at", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "only", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "dry_run", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "no_memo", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "allow_risk", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "job.no_progress_timeout", Sources: []Source{sourceRun, code, Default}},
		{Key: "job.retry_backoff", Sources: []Source{sourceRun, code, Default}},
		{Key: "owner_execution", Sources: []Source{sourceRun, Default}},
		{Key: "job.timeout", Sources: []Source{sourceRun, code, Default}},
		{Key: "approval.wait", Sources: []Source{sourceRun, code, Default}},
		{Key: "job.retry", Sources: []Source{sourceRun, code, Default}},
		{Key: "job.memo_ttl", Sources: []Source{sourceRun, code, Default}},
		{Key: "claim_wait", Sources: []Source{sourceRun, code, Default}},
		{Key: "debug.pause", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "debug", Sources: []Source{Env, sourceRun, Default}},
		{Key: "publish", Sources: []Source{Flag, sourceRun, Default}},
		{Key: "cache_from", Sources: []Source{Flag, sourceRun, machine, Default}},
		{Key: "source", Sources: []Source{sourceRun, projectPipeline, code, Default}},
		{Key: "run.submit_env_allow", Sources: []Source{sourceRun, machine, Default}},
	}
}
