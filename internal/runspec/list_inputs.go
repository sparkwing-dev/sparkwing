package runspec

import "encoding/json"

// ListInputs carries the sealed request identity and the fields displayed in a run list.
type ListInputs struct {
	listSeal
	Lineage Lineage `json:"lineage"`
}

type listSeal struct {
	RunID   string      `json:"run_id"`
	Request listRequest `json:"request"`
}

type listRequest struct {
	Team     string  `json:"team"`
	Pipeline string  `json:"pipeline"`
	Agent    string  `json:"agent,omitempty"`
	Git      listGit `json:"git"`
}

type listGit struct {
	Repository Repository `json:"repository"`
	Ref        string     `json:"ref"`
	SHA        string     `json:"sha"`
}

// NewListInputs projects an admitted request and the lineage of this attempt.
func NewListInputs(seal SealedRequest, lineage Lineage) ListInputs {
	r := seal.Request
	req := listRequest{
		Team: r.Team, Pipeline: r.Pipeline, Agent: r.Agent,
		Git: listGit{Repository: r.Git.Repository.ForDisplay(), Ref: r.Git.Ref, SHA: r.Git.SHA},
	}
	return ListInputs{listSeal: listSeal{RunID: seal.RunID, Request: req}, Lineage: lineage}
}

// PersistedListInputs reads only the public fields from a stored request and its execution lineage.
func PersistedListInputs(request, lineage []byte) (ListInputs, error) {
	var inputs ListInputs
	if err := json.Unmarshal(request, &inputs.listSeal); err != nil {
		return ListInputs{}, err
	}
	inputs.Request.Git.Repository = inputs.Request.Git.Repository.ForDisplay()
	if len(lineage) != 0 {
		if err := json.Unmarshal(lineage, &inputs.Lineage); err != nil {
			return ListInputs{}, err
		}
	}
	return inputs, nil
}
