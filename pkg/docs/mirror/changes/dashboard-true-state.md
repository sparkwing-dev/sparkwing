### Fixed

- **dashboard:** Queue and Capacity no longer report a stopped daemon while loading
  Until the first answer, the status dot said no admission daemon was running.
  It now says the admission queue is being read.
- **dashboard:** The Pipelines view describes its list and failed count correctly
  It said the list comes from `pipelines.yaml` and that cancelled runs count as
  failed. The list holds every pipeline with a run, trigger or schedule, and the
  failed count leaves out cancelled runs.
- **dashboard:** The Analytics chart of run counts is titled `Run outcomes`
  It was titled `Success Rate`, but it never showed a rate.
- **dashboard:** Find in a run starts at the first match
  The first Enter jumped to the second match. Now Enter goes to the first and
  Shift+Enter to the last. Until you jump, the
  counter shows how many matches there are.
- **dashboard:** A cancelled step is amber in the step graph
  It was gray there and amber in the job list.
