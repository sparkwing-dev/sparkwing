package admission

import "errors"

// DefaultChargeCores charges unhinted execution against one core.
const DefaultChargeCores = 1.0

var (
	errInvalidConfig = errors.New("admission: invalid config")

	ErrInvalidRequest = errors.New("admission: invalid request")

	ErrNeverAdmissible = errors.New("admission: request can never be admitted")

	ErrDuplicateID = errors.New("admission: participant id already holds or waits")

	errUnknownLease = errors.New("admission: unknown lease")

	errInvalidHeadroom = errors.New("admission: invalid headroom")

	errInvalidResize = errors.New("admission: invalid resize")

	errInvalidSnapshot = errors.New("admission: invalid snapshot")
)

type Request struct {
	ID string

	OwnerID string

	// RunArrival is the machine-assigned order of the run across its participants.
	RunArrival uint64

	Cores float64

	SoftCores bool

	StrictCores bool

	MemoryBytes uint64

	Priority int

	Class WorkloadClass

	ExpectedP99MS int64

	BurstCores bool

	// Rank orders a run's own waiters: a larger rank takes the earliest queue position the run already holds
	// among its lower-ranked waiters. Zero leaves arrival order.
	Rank int64
}

type LeaseID string

type Lease struct {
	ID    LeaseID
	Token string
}

type DecisionKind string

const (
	DecisionGranted DecisionKind = "granted"

	DecisionQueued DecisionKind = "queued"
)

type Decision struct {
	Kind DecisionKind

	Lease Lease

	Position int
}

type EventKind string

const (
	EventGranted EventKind = "granted"

	EventQueued EventKind = "queued"

	EventPromoted EventKind = "promoted"

	EventBackfilled EventKind = "backfilled"

	EventReleased EventKind = "released"

	EventReprioritized EventKind = "reprioritized"
)

type grantRoom struct {
	MilliCores  int64
	MemoryBytes uint64
}

// GrantCapacity records ordinary host availability at one ledger transition.
type GrantCapacity struct {
	Before, After                                          grantRoom
	BudgetMilliCores, HeadroomMilliCores, ChargeMilliCores int64
}

type Event struct {
	Capacity *GrantCapacity `json:"-"`

	Seq uint64 `json:"seq"`

	Kind EventKind `json:"kind"`

	RequestID string `json:"request_id"`

	Lease LeaseID `json:"lease,omitempty"`

	Position int `json:"position,omitempty"`

	BypassedBy string `json:"bypassed_by,omitempty"`

	BackfillCount uint64 `json:"backfill_count,omitempty"`

	BackfillDelayMS int64 `json:"backfill_delay_ms,omitempty"`

	Priority int `json:"priority,omitempty"`
}
