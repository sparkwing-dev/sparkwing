# Local controller transport

`DialSocket` and `ListenSocket` own the local transport for the controller API,
including machine admission. `SocketPath` and `APISocketPath` select stable home-bound endpoint
keys. Each key carries a random id recorded in the home's `wingd/socket-id`, so
another account cannot predict and pre-create it. Unix uses those keys as socket
paths and, on bind, removes this account's socket directories that hold only
dead sockets. Windows hashes the normalized key into a local named-pipe name. Environment variables and request fields cannot
select a peer identity.

`wingd/client.NewAPIClient` carries HTTP to `APISocketPath` through `DialSocket`
on every platform. `APIBaseURL` supplies the HTTP request origin. The transport
ignores request network addresses, consults no proxy and follows no redirects.
It preserves response statuses and bodies and performs no application retries.
Callers supply it as `EngineOptions.HTTP` and `APIBaseURL` as `EngineOptions.URL`;
the shared clients' route policy owns any retry. Close idle connections when finished.

`wingd/client.Probe` supplies daemon readiness, draining and API diagnostics.
Admission clients retain the controller version for diagnostics. Incompatible
clients receive an error naming their version, the controller version and
`sparkwing pipeline upgrade`. The admission frame protocol has no compatibility
relay.

Machine admission uses `/api/v1/local/admission` on `api.sock`. A client request
key creates one durable ticket or grant. Ticket GET and lease-watch requests
can wait about 20 seconds and wake after the relevant state commits. Dropped
polls retry the same ticket without losing its arrival. DELETE releases or
cancels idempotently, and the client repeats it until the controller answers or
the client process exits. Queue, priority and live process metrics use the same
verified-peer HTTP transport.

The ticket binds the holder root PID and process start time to the verified
socket peer's account. The controller checks process liveness on decisions and
periodically. A gone or reused holder releases capacity. Inspection errors keep
it. A connection closing never releases admission, and there is no renewal or
expiry. The complete ledger and ticket receipts share one store transaction.

`ListenSocket` yields `authenticatedAPIConn` only after checking the kernel identity against
the controller account. Unix supplies the socket peer UID. Windows reads one
transport preamble byte, obtains the pipe client's identification token and
checks its SID. Anonymous tokens, malformed preambles and missing credentials
fail closed. Successful authentication consumes and acknowledges the preamble
before application traffic starts. `authenticatedAPIConn.PeerIdentity` returns a snapshot.

`LocalController.HTTP` returns the shared API and dashboard handlers. The local
runtime serves them through `LocalHTTP`, which carries `authenticatedAPIConn` identity in
each API request context. The route authorizer reads `LocalPeer(request.Context())`.
Request headers and remote addresses cannot replace that identity. Dashboard
handlers retain their browser authentication. Every HTTP serving exit cancels
its request contexts, including listener failure with hijacked handlers. Shutdown
uses `apiDrainWindow` for graceful drain, closes remaining HTTP connections and
joins handlers before the runtime closes its store. Listener failures remain
observable after handler cleanup and store close. `TestLocalHTTP` and
`FuzzLocalHTTPIdentity` cover this composition with in-memory connections.

The runtime counts accepted dashboard connections until close, including
keep-alive and hijacked connections. Repeated or concurrent closes release one
hold. These counts join the shared controller's activity without replacing its
run, queue or lease counts. API connections add no dashboard hold.
`TestLocalRuntimeDashboardConnectionsHoldIdle` exercises the serving loop,
status, idle timer and joined shutdown over in-memory connections.

Windows pipes have a protected owner-only DACL, reject remote clients and use
first-instance ownership. Clients check the pipe owner before sending the
preamble and request identification-level impersonation. The server reads the
token on a dedicated locked OS thread. A thread that cannot revert exits with
its goroutine. The implementation follows Microsoft's
[pipe security](https://learn.microsoft.com/en-us/windows/win32/ipc/named-pipe-security-and-access-rights)
and [client impersonation](https://learn.microsoft.com/en-us/windows/win32/api/namedpipeapi/nf-namedpipeapi-impersonatenamedpipeclient)
contracts.

Caller cancellation bounds connection and handshake work. The server uses
`limits.LocalControllerHandshake`. Listener closure cancels and joins pending
connects and authentication, while authenticated connections survive for drain.
The runtime retains its existing home election until admission workers and API
requests join. A Windows replacement binds after accepted connections close.

The Windows tests cover SID delivery, owner-only DACLs, exclusive binding,
cancellation, incomplete authentication, immediate rebinding after shutdown and
authenticated connection survival. The property test varies the preamble,
anonymous token and forged SID bytes. Native Windows execution and a distinct
account's connection remain required acceptance evidence. Cross-compilation
does not satisfy `credentials-windows-local-subject`.
