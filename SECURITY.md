# Security policy

## Supported versions

Only the latest minor release line of each module receives security fixes. Modules are
versioned together (`<module>/vX.Y.Z` tags), so upgrade every gofi module to the same version.

## Reporting a vulnerability

Do **not** open a public issue. Report privately through
[GitHub private vulnerability reporting](https://github.com/joaoprofile/gofi-sdk-go/security/advisories/new).

Include the affected module and version, a description of the impact and, when possible,
a minimal reproduction. We acknowledge reports within 3 business days and aim to ship a fix
for critical and high severity issues within 30 days, coordinating disclosure with the reporter.

## What CI checks on every change

- `govulncheck` on every module (known vulnerabilities in reachable code).
- `gosec` and `staticcheck` static analysis.
- `gitleaks` over the full git history.
- `go test -race` plus integration contracts against real brokers and PostgreSQL.
- Dependabot keeps Go modules and GitHub Actions current; actions are pinned by commit SHA.

## Hardening guidance for consumers

- Run with `APP_ENVIRONMENT=prod` (or `stage`). It disables `.env` loading and turns on the transport
  guard: `Build` fails when the database, cache, broker, OTLP exporter, object storage or SMTP server is
  reached without verified TLS, or when `TLS_INSECURE_SKIP_VERIFY` is set.
- `GOFI_ALLOW_INSECURE_TRANSPORT=<resource,...>` downgrades that refusal to a logged warning. Treat
  every use as a documented exception, not a default.
- If the pod itself is exposed without an ingress or mesh terminating TLS, set `HTTP_REQUIRE_TLS=true`
  so an HTTP server without TLS fails the build instead of logging a warning.
- Behind a load balancer, set `TrustedProxies` (`HTTP_TRUSTED_PROXIES`) explicitly; no proxy is
  trusted by default.
- Every route built with `PrivateRoutes` needs `UseAuth`: without it the server does not start and the
  route answers 401. If authentication happens elsewhere, declare the routes with `PublicRoutes`.
- With mTLS, only `verify_if_given` and `require_and_verify` check certificates against the client CA;
  the other modes are refused when a CA is set.
- gRPC public methods (`grpcx.AuthConfig.PublicMethods`, `grpcauth.WithPublicMethods`) match exactly.
  End an entry in `/` or `.` only to open a whole service or package.
- Cross-origin protection (CSRF) is on for every route, trusting the route's CORS origins. Keep
  `AllowedOrigins` exact and never disable the protection on cookie-authenticated routes.
- Keep secrets out of `ClaimsExtra`: it travels inside the JWT. Use `SessionExtra` for server-side data.
- Store sessions in Redis (`CACHE_TYPE=redis`) so login throttling, single-use tenant tickets and
  revocation work across replicas; in-memory sessions are refused in `stage`/`prod`.
- Login limits count attempts in progress and apply per e-mail and per client IP. Pass the real client
  IP: with the proxy's address, every user behind it shares one limit.
- A custom `LoginThrottler` should implement `port.LoginReleaser`, and a wrapper must forward `Release`;
  otherwise a burst of parallel guesses is not limited. A custom `SessionPort` should set `RevokeReason`.
- OIDC issuers must use https (http only on loopback).
- Do not pass user input that may contain `|` to `session.NewKey`.
- Configure a `DeadLetterTopic` for every consumer; without one, poison messages are redelivered
  indefinitely instead of being dropped.
- Load secrets through `secret://` references or `*_FILE` variables instead of plain environment values.
- Never pass request data as SQL identifiers (sort fields, columns); map API names to columns with `filter.Mapping`.
- Keep presigned URL lifetimes short (minutes). OCI pre-authenticated requests cannot be revoked by
  the URL holder; `BUCKET_PRESIGN_MAX_TTL` lowers the 7-day cap enforced by `PresignGet`.
- Schedule jobs that run on several replicas with a `RedisLocker` and `ScheduleJobCtx`; pass
  `cronjob.FencingToken(ctx)` to the writes a job makes, so a run whose lease expired cannot
  overwrite the work of the next one. A run is cancelled before its lease expires, so jobs must honour
  `ctx`.
- Logs are masked by attribute key only. Structs, raw JSON, error texts and the message itself are
  written as they are: give types that hold secrets a `LogValue` method.
- Set `filter.Filters.Tenant` from the authenticated user; it is never read from a request body.
- Full-text suggestions are separate per tenant only when the index declares `Spec.Scope`; pass the
  tenant with `Search.Scope` and keep the tenant condition in the query itself.
- Keep credentials out of `CACHE_URI` and broker addresses; use the password settings.
