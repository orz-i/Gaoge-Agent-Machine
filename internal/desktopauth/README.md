# Target desktop authorization

`serve`, `connect`, `connect --daemon` and `daemon install` accept
`--desktop-policy-file FILE`. Use a private regular file in a private directory
outside the workspace (Unix `0600` and `0700`, Windows owner-only ACLs). Keep
the parent directory stable and replace the file atomically. For a policy-based
daemon, keep `daemon.json` and the service definition outside the workspace too.
The 1 MiB JSON limit applies to the entire policy. Only the absolute path is
persisted by the daemon.

Omitting the policy on first setup preserves legacy access and offers no
negotiated profiles. With a file, an absent grant denies access. Replace the
document with `{"version":1}` to revoke **all** desktop grants. A missing or
unreadable file fails closed. Reinstalling retains the configured path unless
explicitly overridden. `gam daemon install --desktop-policy-file=` removes the
path and **restores legacy rules**.

For host observation only, use `--allow-host-desktop` and this file.

```json
{"version":1,"interactive":["read_only"]}
```

`interactive` enumerates individual uses of `local` (`read_only`, `targeted`,
`shared`). `legacyMachines` lists exact machine IDs permitted to use the full
old protocol. All host uses require `--allow-host-desktop`. Writable negotiated
profiles require the operator's Ed25519 public key in padded standard base64.

The following managed template needs a real acceptance record and live driver
evidence. The placeholders deliberately fail validation. Record only actions
and observations verified together for that app, image and worker version.

```json
{
  "version": 1,
  "operatorPublicKey": "<base64 of 32 public key bytes>",
  "legacyMachines": [],
  "managed": [{
    "machineId": "<64 lowercase hex digits>",
    "runtime": "docker",
    "imageId": "sha256:<64 lowercase hex digits>",
    "workerVersion": "<exact driver worker version>",
    "expiresAt": "<RFC 3339 timestamp>",
    "accepted": {
      "target": "managed", "inputPolicy": "isolated", "appId": "<verified app ID>",
      "observations": ["screenshot"], "actions": [{"kind":"type"}]
    }
  }]
}
```

## Server integration

1. Read `p, err := s.desktopPolicy.Read(s.allowHostDesktop)` for each discovery
   and admission. Fail closed on errors, keeping private paths out of HTTP
   responses. Check `p.AllowsLegacy(mid)` separately for old sessions, including
   live requests and streams. Preserve the existing backend restrictions.
2. Call `p.MayDiscover(mid)` before platform readiness. For `local`, gate each
   purpose with `p.AllowsInteractive(inputPolicy)` before any host query. Build
   `desktopauth.Target{MachineID: "local"}` or supply all four fields from trusted
   container evidence. Use the configured runtime (`docker` or `wslc`), actual
   image content ID and independently verified worker version. Never trust a tag,
   a client's profile or a public Machine desktop boolean as evidence.
3. Use `p.Filter(target, offers)` on proven driver candidates. Include displays
   only with interactive offers. Check `p.Allows(target, req.Require)` and
   `discovery.Match(req)` before launch. Pin that decision and exact target.
4. In `StrictDesktopOptions.Reauthorize`, call `p.Reauthorize(target, req.Require)`
   using the admission policy. Check the live instance and driver binding as well.
   Use the same callback at registration and during the session. It rereads the
   policy, rejects expired or narrowed grants and detects operator rotation.
   Cancel and clean up on failure. No new admission lock is needed for file reads.
5. For a negotiated transfer call `p.AuthorizeControl(target, bound, sid, req,
   r.Header.Values(desktopauth.AuthorizationHeader))`. Only success permits
   `session.Control(ctx, req, true)`. The lease checks the live epoch and manual
   return token, cancels old input and rotates credentials even on manual reclaim.

The signing caller keeps the private key and uses `SignControl`. For external
signers, sign the UTF-8 bytes of `gam.desktop.control.v1`, machine ID, session ID,
requested owner and current unsigned decimal epoch joined by LF, with no final
LF. Send the Ed25519 signature as one padded standard base64 value in
`X-Desktop-Control-Authorization`, independently of the automation Bearer.
