package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/propagation"

	hosterr "github.com/sparkwing-dev/sparkwing/internal/apierr"
	"github.com/sparkwing-dev/sparkwing/internal/capability"
	"github.com/sparkwing-dev/sparkwing/internal/controllerwire"
	"github.com/sparkwing-dev/sparkwing/internal/localhostwire"
	"github.com/sparkwing-dev/sparkwing/internal/otelutil"
	"github.com/sparkwing-dev/sparkwing/internal/runspec"
	"github.com/sparkwing-dev/sparkwing/internal/runstate"

	nodewire "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"

	strictjson "sigs.k8s.io/json"
)

// ErrResponseNotObject marks a reply with no usable controller envelope.
var ErrResponseNotObject = errors.New("controller response must be a JSON object")

type engineClient struct {
	compactExchange bool
	base            string
	http            *http.Client
	calls           *http.Client
	callBound       time.Duration
	bearer          func(context.Context) (string, error)
	launcher        bool
	holdLogs        bool
}

func (c *engineClient) request(ctx context.Context, method, pattern, path, key string, input, output any) error {
	return c.send(ctx, method, pattern, path, key, input, output, nil)
}

type heldRead struct {
	compact     bool
	compactRoot runspec.Hash
	after       string
	wait        time.Duration
	version     string
	unmodified  bool
	logs        bool
	logHeld     bool
	// perf: spec names the sealed spec the owner holds; specOmitted is the hash the answer left out.
	spec        string
	specOmitted string
	rowsHeld    string
	rowsBase    string
	// perf: accepted names the accepted identity the node host holds; acceptedOmitted is echoed on omission.
	accepted                 string
	acceptedOmitted          string
	acceptedOmittedMalformed bool
	acceptedGeneration       int64
}

func (c *engineClient) send(ctx context.Context, method, pattern, path, key string, input, output any, held *heldRead) (resultErr error) {
	policy, ok := capability.LookupRoute(method, pattern)
	if !ok {
		return &apierr.Error{Code: hosterr.PolicyMissing, Message: "controller route has no policy"}
	}
	ctx, timing := traceControllerRequest(ctx, method, pattern)
	defer func() {
		if errors.Is(context.Cause(ctx), errCallDeadline) && errors.Is(resultErr, context.DeadlineExceeded) {
			resultErr = fmt.Errorf("controller %s %s: %w", method, path, errCallDeadline)
		}
		timing.Phase("rpc.complete")
		timing.Finish(resultErr)
	}()
	httpClient := c.http
	if c.calls != nil {
		var wait time.Duration
		if held != nil {
			wait = held.wait
		}
		var cancel context.CancelFunc
		ctx, cancel = c.callContext(ctx, wait)
		defer cancel()
		httpClient = c.calls
	}
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			return fmt.Errorf("encode controller request: %w", err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create controller request: %w", err)
	}
	// safety: propagate trace identity only; baggage can contain arbitrary caller data.
	(propagation.TraceContext{}).Inject(ctx, propagation.HeaderCarrier(req.Header))
	req.Header.Set("Accept", "application/json")
	if c.compactExchange && path == "/api/v1/claims/exchange" || held != nil && held.compact {
		req.Header.Set(controllerwire.CompactExchangeHeader, "v1")
	}
	if claim, ok := input.(controllerwire.ClaimRequest); ok && claim.MaxConcurrent > 0 {
		req.Header.Set(controllerwire.RunnerMaxConcurrentHeader, strconv.Itoa(claim.MaxConcurrent))
	}
	if claim, ok := input.(controllerwire.ClaimRequest); ok && claim.CompactSource {
		req.Header.Set(controllerwire.ClaimSourceFormatHeader, controllerwire.ClaimSourceFormatV1)
	}
	if claim, ok := input.(controllerwire.ClaimRequest); ok && claim.Wait > 0 {
		req.Header.Set(controllerwire.ClaimWaitHeader, strconv.FormatInt(claim.Wait.Milliseconds(), 10))
	}
	if reconcile, ok := input.(controllerwire.ReconcileRequest); ok && reconcile.FenceOnly {
		req.Header.Set(controllerwire.ReconcileAwardRequestHeader, controllerwire.ReconcileFenceFormat)
	}
	if syncReq, ok := input.(controllerwire.LauncherSyncRequest); ok && syncReq.CompactActivations {
		req.Header.Set(controllerwire.LauncherSyncResponseFormatHeader, controllerwire.LauncherSyncActivationCompactV1)
	}
	if command, ok := input.(runstate.NodeCommandPayload); ok && command.Extra.ExitedAt != nil {
		req.Header.Set(controllerwire.NodeExitedAtHeader, command.Extra.ExitedAt.UTC().Format(time.RFC3339Nano))
	}
	if command, ok := input.(runstate.NodeCommandPayload); ok && command.Extra.AdmittedAt != nil {
		req.Header.Set(controllerwire.NodeAdmittedAtHeader, command.Extra.AdmittedAt.UTC().Format(time.RFC3339Nano))
	}
	if command, ok := input.(runstate.NodeCommandPayload); ok && command.Extra.BodySkipped != "" {
		req.Header.Set(controllerwire.NodeBodySkippedHeader, command.Extra.BodySkipped)
	}
	if create, ok := input.(controllerwire.CreateRunRequest); ok && create.Hook != "" {
		req.Header.Set(controllerwire.HookHeader, string(create.Hook))
	}
	if create, ok := input.(controllerwire.CreateRunRequest); ok && create.UncommittedChanges {
		req.Header.Set(controllerwire.UncommittedChangesHeader, "true")
	}
	if plan, ok := input.(controllerwire.PlanSubmission); ok && plan.Hook != "" {
		req.Header.Set(controllerwire.HookHeader, string(plan.Hook))
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if held != nil && held.after != "" {
		req.Header.Set("If-None-Match", `W/"`+held.after+`"`)
		req.Header.Set(localhostwire.SnapshotWaitHeader, strconv.FormatInt(held.wait.Milliseconds(), 10))
	}
	if held != nil && held.logs {
		req.Header.Set(localhostwire.LogWaitHeader, strconv.FormatInt(held.wait.Milliseconds(), 10))
	}
	if held != nil && (held.after != "" || held.logs) && httpClient.Timeout > 0 {
		extended := *httpClient
		extended.Timeout += held.wait
		httpClient = &extended
	}
	if held != nil && held.spec != "" {
		req.Header.Set(localhostwire.SpecHeldHeader, held.spec)
	}
	if held != nil && held.rowsHeld != "" {
		req.Header.Set(localhostwire.RowsHeldHeader, held.rowsHeld)
	}
	if held != nil && held.accepted != "" {
		req.Header.Set(localhostwire.AcceptedHeldHeader, held.accepted)
	}

	if c.bearer != nil {
		bearerCtx, bearerTiming := otelutil.StartOperation(ctx, "controller.bearer")
		bearer, err := c.bearer(bearerCtx)
		bearerTiming.Finish(err)
		if err != nil {
			return err
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
	}
	mayRetry := policy.Retry == capability.RetrySafe || policy.Retry == capability.RetryExactBody || policy.Retry == capability.RetryIdempotencyKey && key != ""
	retries := unavailableRetries
	recoverIntake := false
	// safety: intake replay cannot recover a lost one-time here bearer.
	switch input := input.(type) {
	case controllerwire.CreateRunRequest:
		mayRetry = mayRetry && input.Request.Options.Runner.Value.Kind != runspec.RunnerHere
		recoverIntake = mayRetry
		if recoverIntake {
			// safety: keyed intake must span controller replacement without losing its request identity.
			retries = 8
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			req = req.WithContext(ctx)
		}
	case controllerwire.RetryRequest:
		// safety: the source run's sealed runner selection is unavailable at this boundary.
		mayRetry = false
	case controllerwire.LauncherSyncRequest:
		if len(input.Activations) > 0 {
			// safety: activations seal hosts and update accounting, so ambiguous replies must never auto-replay.
			mayRetry = false
		}
	}
	if !mayRetry {
		// safety: net/http otherwise replays keyed POSTs after a reused connection loses its reply.
		req.GetBody = nil
	}
	for attempt := 0; ; attempt++ {
		wait := RetryBackoff(attempt, 0)
		if recoverIntake {
			wait = time.Duration(1<<attempt) * 100 * time.Millisecond
		}
		timing.Phase("http.attempt")
		resp, requestErr := httpClient.Do(req)
		if requestErr != nil {
			if !mayRetry || attempt >= retries || ctx.Err() != nil || !RetryableTransportError(requestErr) {
				return fmt.Errorf("cannot connect to controller %s: %w; check its URL with sparkwing profiles show --profile NAME, repair it with sparkwing profiles set --profile NAME --controller URL, and check your network and whether the controller is running", c.base, requestErr)
			}
			if err := waitFor(ctx, wait); err != nil {
				return err
			}
		} else {
			if held != nil {
				held.logHeld = resp.Header.Get(localhostwire.LogHeldHeader) == "1"
				held.specOmitted = resp.Header.Get(localhostwire.SpecOmittedHeader)
				held.rowsBase = resp.Header.Get(localhostwire.RowsBaseHeader)
				held.version, _ = strings.CutPrefix(strings.TrimSuffix(strings.TrimPrefix(resp.Header.Get("ETag"), "W/"), `"`), `"`)
				held.acceptedOmitted, held.acceptedOmittedMalformed = parseAcceptedOmittedHeader(resp.Header)
				held.acceptedGeneration = parseAcceptedGenerationHeader(resp.Header)
				held.compactRoot = ""
				if roots := resp.Header.Values(controllerwire.CompactExchangeRootHeader); len(roots) == 1 {
					held.compactRoot = runspec.Hash(roots[0])
				}
				if resp.StatusCode == http.StatusNotModified {
					held.unmodified = true
					return resp.Body.Close()
				}
			}
			retry, err := c.readResponse(resp, output)
			if request, ok := input.(controllerwire.ReconcileRequest); ok && err == nil {
				if response, ok := output.(*controllerwire.ReconcileResponse); ok {
					err = reconcileAwardFormat(request, response)
				}
			}
			timing.Phase("http.response_body_complete")
			// safety: the node host retries a rate-limited node transition within its lease, so retrying here too
			// would let one request outlive that bound.
			if _, nodeCommand := input.(runstate.NodeCommandPayload); nodeCommand && resp.StatusCode == http.StatusTooManyRequests {
				retry = false
			}
			advised, ok := parseRetryAfter(resp)
			if !mayRetry || attempt >= retries || !retry || ctx.Err() != nil || !ok && !recoverIntake {
				if err != nil {
					return &RequestError{Method: req.Method, Path: req.URL.Path, Err: err}
				}
				return nil
			}
			if ok && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) {
				// safety: jitter above the whole-second advice keeps callers refused together from returning together.
				advised += RetryJitter(attempt)
			}
			wait = max(wait, advised)
			if waitErr := waitFor(ctx, wait); waitErr != nil {
				return &RequestError{Method: req.Method, Path: req.URL.Path, Err: errors.Join(err, waitErr)}
			}
		}
		next, err := rewind(req)
		if err != nil {
			return fmt.Errorf("replay controller request: %w", err)
		}
		req = next
	}
}

func reconcileAwardFormat(request controllerwire.ReconcileRequest, response *controllerwire.ReconcileResponse) error {
	if response.Fence != nil && (!request.FenceOnly || response.Claim != nil || response.Kind != string(runstate.Execute)) {
		return &apierr.Error{Code: apierr.ProtocolError, Message: "controller returned an inconsistent reconcile award format"}
	}
	return nil
}

// RequestError is a controller reply that failed one request. Its text names
// the route for logs; a CLI renders Err and the subject the user typed instead.
type RequestError struct {
	Method, Path string
	Err          error
}

func (e *RequestError) Error() string {
	return fmt.Sprintf("controller %s %s: %v", e.Method, e.Path, e.Err)
}

func (e *RequestError) Unwrap() error { return e.Err }

// safety: scheduling snapshots repeat plan declarations and accepted expansions, so
// allow ample space beyond the 4 MiB plan while bounding a faulty peer.
const maxEngineResponseBytes = 64 << 20

func (c *engineClient) readResponse(resp *http.Response, output any) (bool, error) {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxEngineResponseBytes+1))
	closeErr := resp.Body.Close()
	if err != nil {
		return false, fmt.Errorf("read controller response: %w", err)
	}
	if len(data) > maxEngineResponseBytes {
		return false, fmt.Errorf("controller response exceeds %d bytes; contact support through the console Help menu with the operation and run ID", maxEngineResponseBytes)
	}
	if closeErr != nil {
		return false, fmt.Errorf("close controller response: %w", closeErr)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return false, &apierr.Error{Code: apierr.ProtocolError, Message: "controller API redirects are refused"}
	}
	if resp.StatusCode == http.StatusNoContent && output == nil && len(bytes.TrimSpace(data)) == 0 {
		return false, nil
	}
	success := resp.StatusCode >= 200 && resp.StatusCode < 300
	if page, ok := output.(*negotiatedRunPage); ok && success {
		output, err = page.destination(data)
		if err != nil {
			return false, fmt.Errorf("decode run page view: %w", err)
		}
	}
	var resultType reflect.Type
	if output != nil {
		resultType = reflect.TypeOf(output).Elem()
	}
	if resultType == reflect.TypeFor[*nodewire.JobFailure]() {
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
			return false, json.Unmarshal(data, output)
		}
		resultType = resultType.Elem()
	}
	var fields map[string]json.RawMessage
	var check responseCheck
	if success {
		check, err = checkResponse(data, resultType)
	} else {
		fields, err = responseObject(data)
	}
	if err != nil {
		if resp.StatusCode >= http.StatusInternalServerError && resp.StatusCode <= 599 && (errors.Is(err, ErrResponseNotObject) || !json.Valid(data)) {
			failure := &apierr.Error{Code: hosterr.Unavailable, Message: fmt.Sprintf("controller gateway returned HTTP %d %s without a JSON error envelope", resp.StatusCode, http.StatusText(resp.StatusCode))}
			if delay, ok := parseRetryAfter(resp); ok {
				failure.Details = map[string]any{"retry_after_ms": delay.Milliseconds()}
			}
			return true, &gatewayError{failure: failure}
		}
		if success && resultType == reflect.TypeFor[controllerwire.LauncherSyncResponse]() {
			return false, launcherSyncProtocolError(err)
		}
		return false, fmt.Errorf("controller HTTP %d %s: %w", resp.StatusCode, http.StatusText(resp.StatusCode), err)
	}
	if !success {
		inner, ok := fields["error"]
		if !ok {
			return false, fmt.Errorf("controller response is missing its error envelope")
		}
		failure, err := apierr.DecodeInner(inner)
		if err != nil {
			return false, fmt.Errorf("decode controller error: %w", err)
		}
		if failure == nil {
			return false, fmt.Errorf("controller error is null")
		}
		if id := resp.Header.Get("X-Request-Id"); id != "" && resp.StatusCode >= http.StatusInternalServerError {
			failure.Details = maps.Clone(failure.Details)
			if failure.Details == nil {
				failure.Details = map[string]any{}
			}
			failure.Details["request_id"] = id
		}
		if resp.StatusCode >= http.StatusInternalServerError && failure.Code == hosterr.Unavailable {
			if delay, ok := parseRetryAfter(resp); ok {
				advised, _ := hosterr.RetryDelay(failure)
				failure.Details = maps.Clone(failure.Details)
				if failure.Details == nil {
					failure.Details = map[string]any{}
				}
				failure.Details["retry_after_ms"] = max(delay, advised).Milliseconds()
			}
			return true, &gatewayError{failure: failure}
		}
		retry := resp.StatusCode == http.StatusTooManyRequests && failure.Code == hosterr.RateLimited
		return retry, failure
	}
	// safety: recovery carries a persisted inner error as part of its successful result.
	if check.hasError && resultType != reflect.TypeFor[nodewire.JobFailure]() {
		err := fmt.Errorf("successful controller response contains an error")
		if resultType == reflect.TypeFor[controllerwire.LauncherSyncResponse]() {
			return false, launcherSyncProtocolError(err)
		}
		return false, err
	}
	if output == nil {
		return false, fmt.Errorf("controller operation requires an empty 204 response")
	}
	if check.fieldErr != nil {
		if resultType == reflect.TypeFor[controllerwire.LauncherSyncResponse]() {
			return false, launcherSyncProtocolError(check.fieldErr)
		}
		return false, check.fieldErr
	}
	if err := json.Unmarshal(data, output); err != nil {
		if resultType == reflect.TypeFor[controllerwire.LauncherSyncResponse]() {
			return false, launcherSyncProtocolError(fmt.Errorf("decode controller response: %w", err))
		}
		return false, fmt.Errorf("decode controller response: %w", err)
	}
	if claim, ok := output.(*controllerwire.ClaimResponse); ok {
		claim.PollAfter, _ = parseDelaySeconds(resp.Header.Get(controllerwire.ClaimPollAfterHeader))
		claim.Held = resp.Header.Get(controllerwire.ClaimHeldHeader) != ""
		if claim.Claim != nil && claim.Claim.Delivery == capability.DeliveryDirect && claim.Claim.Unit == capability.UnitNode && claim.Claim.Accepted != nil {
			claim.Claim.Accepted.AcceptedGeneration = parseAcceptedGenerationHeader(resp.Header)
		}
	}
	if exchange, ok := output.(*controllerwire.ExchangeResponse); ok {
		if exchange.Claim.Delivery == capability.DeliveryDirect && exchange.Claim.Unit == capability.UnitNode && exchange.Claim.Accepted != nil {
			exchange.Claim.Accepted.AcceptedGeneration = parseAcceptedGenerationHeader(resp.Header)
		}
	}
	return false, nil
}

func parseAcceptedOmittedHeader(header http.Header) (value string, malformed bool) {
	values := header.Values(localhostwire.AcceptedOmittedHeader)
	if len(values) == 0 {
		return "", false
	}
	if len(values) != 1 {
		return "", true
	}
	if _, ok := localhostwire.ParseAcceptedIdentity(values[0]); !ok {
		return "", true
	}
	return values[0], false
}

func parseAcceptedGenerationHeader(header http.Header) int64 {
	values := header.Values(localhostwire.AcceptedGenerationHeader)
	if len(values) != 1 {
		return 0
	}
	gen, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || gen <= 0 || strconv.FormatInt(gen, 10) != values[0] {
		return 0
	}
	return gen
}

func launcherSyncProtocolError(err error) error {
	var apiErr *apierr.Error
	if errors.As(err, &apiErr) {
		return err
	}
	return &apierr.Error{Code: apierr.ProtocolError, Message: err.Error()}
}

func responseObject(data []byte) (map[string]json.RawMessage, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return nil, ErrResponseNotObject
	}
	var fields map[string]json.RawMessage
	failures, err := strictjson.UnmarshalStrict(data, &fields, strictjson.DisallowDuplicateFields)
	if err != nil {
		_, offset := strictjson.SyntaxErrorOffset(err)
		return nil, fmt.Errorf("%w at byte %d", errMalformedResponse, offset)
	}
	if len(failures) != 0 {
		return nil, errDuplicateResponseKey
	}
	return fields, nil
}
