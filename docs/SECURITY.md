# Security

Never commit bot tokens, webhook secrets, private keys, certificates, spool files, or dead-letter files. Use environment injection or a secret manager, run with a dedicated unprivileged OS user, and restrict spool directories to that user.

Webhook requests are accepted only over POST, are capped at 4 MiB, and must include the Telegram secret header when `WebhookSecret` is configured. The body must be exactly one JSON object; extra trailing values are rejected. Put the listener behind a firewall or reverse proxy and expose only `/healthz` and `/readyz` to monitoring. Use TLS 1.2 or newer. `ReloadingTLSConfig` atomically reloads a valid certificate/key pair for new handshakes and can enforce client certificate verification when mTLS is required; a broken replacement leaves the last valid certificate active.

Handlers execute application code and must validate business inputs, avoid logging secrets, and remain idempotent. Queue and retry semantics are at-least-once. Configure a disk spool when updates must survive process restarts; a polling offset checkpoint is accepted only together with a spool, and spool/checkpoint/dead-letter paths must not overlap. The remote schema endpoint is trusted only when an application explicitly invokes `schema.Fetch`; callers should set an HTTP transport with appropriate proxy, timeout, and certificate policy when fetching it.

`PolicyHooks` are Go-native admission hooks. They may transform or narrow an update, but cannot bypass webhook validation, queue capacity, or ACL decisions. `AuditLog` records ACL decisions and fails closed when durable audit persistence fails.
