# DevPod REST API

The console's API is open to scripts and agents through **personal access
tokens**. The machine-readable index — every endpoint, a one-line summary and
the scope it needs (`x-scope`) — is served at `GET /api/openapi.json`.

## Tokens

Create one in the console: 设置 → 访问令牌. The token (`dpt_<id>_<secret>`) is
shown once; the server keeps only a SHA-256 of the secret.

```sh
export DEVPOD=https://devpod.example.com
export TOKEN=dpt_…
curl -H "Authorization: Bearer $TOKEN" $DEVPOD/api/devpods
```

A token acts as the user who created it, narrowed four ways:

| Control | Effect |
|---|---|
| **Scopes** | Each endpoint needs one scope; anything not ticked is refused with `403 SCOPE`. |
| **DevPod list** (optional) | The token only sees and touches the DevPods named. It then cannot create DevPods or call endpoints that do not belong to one DevPod (audit, keys, …). |
| **Expiry** | 7 days to never; an expired token answers `401`. |

| **Rules** (optional) | What is made with the token is held to machines and to what a container may have — see *A token's own rules* below. |

Revoking a token in the console takes effect at once.

### A token's own rules

A token may carry rules of its own, in the access rules' language: each a
condition (`match`) and an effect, the first whose condition holds
deciding. Where none holds, the token may not use the machine. What
applies is its owner's own decision **and** the token's, both — a token
is never wider than its owner; an admin's token with rules is bound by
them and is no admin's.

```json
{"name": "ci", "scopes": ["jobs:write", "jobs:read", "snapshots:write"],
 "rules": [
   {"match": "partition = gpu and machine != st5",
    "effect": {"allow": true, "noHome": true}},
   {"match": "cluster = a5", "effect": {"allow": true, "readOnly": true}}
 ]}
```

- **The condition** tests `cluster`, `partition` (one the cluster is in),
  `machine` (a name, a glob, or a label `key=value`), joined by `and`,
  `or`, `not`; empty = every machine.
- **The effect** is an access rule's: `allow` with `privileges`
  (`privileged`, `capabilities`, `hostPID`, `hostIPC`, `hostNetwork`) and
  `hostPaths`; `readOnly` (see, not use); and `noHome` — the shared home
  may not be mounted, so what is made must say `spec.home: none` (else
  `403 HOME_DENIED`). `partition` and `noHome` may be used in the access
  rules themselves too.
- **What is refused**: a DevPod or a job that could run only outside the
  rules, or asks more than they give (`ACL_DENIED`, `READ_ONLY`,
  `PRIVILEGE_DENIED`, `HOME_DENIED`; a machine named that the rules keep
  the token off is "not found", as one the access rules hide). A
  reservation of a machine outside them is refused the same way.
- **What a token makes stays inside its rules.** A DevPod or a job made
  with it carries `devpod.io/token: <id>`, and is judged with the token's
  rules wherever it is judged later — a start, a move, the queue placing
  it — whoever acts, its owner in the console too. Changing the rules
  takes effect at once for all of it; revoking the token releases it
  (it is then plainly its owner's).
- **No way round.** `dp` inside what the token made is bound as the
  token is. A token with rules — and that `dp` — changes
  (`devpods:update`, the YAML), and opens shells or runs commands in, only
  what the token made (`403 TOKEN_RULES` otherwise; starting, stopping
  and deleting the owner's other DevPods stays as the scopes say). It
  cannot carry the scopes `admin:*` or `keys:write`, and reaches no
  endpoint under `/api/me/tokens`, `/api/admin/`, nor the password or
  the SSH keys.

Managed in the console (a browser session):

| Endpoint | |
|---|---|
| `POST /api/me/tokens` | `rules` beside the name and scopes |
| `PATCH /api/me/tokens/{id}` | `{"name"?, "rules"?}` — rules given replace them; `[]` leaves the token not narrowed |
| `POST /api/me/tokens:preview` | `{"rules": […]}` → of the machines the caller may use themselves, each with `use`: `ok`, `view` or `no`, and the `rule` that says so; `problems` for rules that cannot be read |
| `GET /api/me/tokens/{id}/record` | what was asked with the token (`?refused=1`: only what was refused), the latest first |

### A token's record

Every request made with a token is kept as an event of kind `token`
about the token (`object`: its id, `owner`: whose it is): `use` when it
was served, `refused` when it was not — with the request and its answer
(`detail`: `POST /api/devpods → 403`), the error code (`reason`) and
where it came from. Reads that are served are kept once a minute per
endpoint; whatever changes something, and whatever is refused, every
time. Making, changing and revoking a token are events of the same kind
(`create`, `change`, `revoke`). `GET /api/me/tokens` says for each token
when it was last used (`lastUsed`) and how many requests were refused in
the last week (`refused`, 100 = that many or more). The record needs the
audit store; an admin reads anyone's with `GET /api/audit/events?kind=token`.

### Scopes

| Scope | Allows |
|---|---|
| `devpods:read` | List and read DevPods, their events and status stream |
| `devpods:create` | Create a DevPod |
| `devpods:power` | Start, stop (hibernate), redeploy |
| `devpods:update` | Change image, CPU / memory / GPU, shell, collaborators |
| `devpods:delete` | Delete a DevPod |
| `metrics:read` | Live and historical metrics, processes, container facts |
| `shell` | Open the web terminal (WebSocket) |
| `http:read` / `http:write` / `http:connect` | See port links / make ports public, reset the address / get a ticket for a private port |
| `reservations:read` / `reservations:write` | See the node reservation timeline / reserve, move, extend, cancel |
| `configs:read` / `configs:write` | See saved configs (mine, shared with me, public) / save, change, share, delete them |
| `audit:read` | Sessions, commands, file records, replays (your own) |
| `snapshots:read` / `snapshots:write` | See saved images and follow a save / save a DevPod as an image, cancel, forget |
| `keys:read` / `keys:write` | SSH public keys |
| `registries:read` / `registries:write` | See the image registries you saved credentials for / add, replace, remove them (passwords are never returned) |
| `admin:read` | Act as admin for reads (everyone's DevPods, nodes, users, audit). Admins only |
| `admin:write` | Act as admin for changes (other users' DevPods, users, policies, disconnect). Admins only |

An admin's token **without** admin scopes behaves like an ordinary user's
token. `PATCH /api/devpods/{name}` needs `devpods:power` for `{"running": …}`
and `devpods:update` for anything else. Tokens can never change the password
or manage tokens.

## Saving a DevPod as an image

Scopes: `snapshots:read` (list, read, follow progress) and `snapshots:write`
(save, cancel, forget).

| Call | What it does |
|---|---|
| `POST /api/devpods/{name}/snapshots` | Save a running DevPod. `{name, tag?, pause?}` goes to the platform registry (the server builds the address); `{image, pushAuth?: {username, password}, pause?}` goes to an address you name. It is pushed with `pushAuth`; without it, with the credential you saved for that registry; without either, with no credentials at all (a registry that takes pushes without a login) — the platform's own credentials are only ever used for your place in the platform registry. `400 PUSH_AUTH_REQUIRED` (half a credential), `409 NOT_RUNNING` / `IMAGE_BUSY` / `SNAPSHOT_QUOTA` |
| `GET /api/snapshots[?devpod=][&scope=all]` | Your snapshots (`scope=all`: everyone's, admins) |
| `GET /api/snapshots/{id}` | One snapshot: `{id, devpod, owner, image, phase, digest, sizeBytes, message, customRegistry, createdAt, startedAt, completedAt}` |
| `GET /api/snapshots/{id}/progress` | Server-sent events until it ends; each `data:` is `{phase, stage, elapsedSeconds, sizeBytes?, digest?, message?, lines}` with `stage` one of `pending`, `commit`, `push`, `done`, `error`, and `lines` the last lines of the job's output |
| `DELETE /api/snapshots/{id}` | Cancel a running snapshot, or forget a finished one (the image stays in the registry) |

The image holds the container's own filesystem, not its persistent volume
(usually the home directory). Credentials sent in `pushAuth` are used for that
one push and are never returned by the API.

The save runs on the DevPod's machine, on that machine's own network (the
host network): the push reaches a registry the machines reach, whatever the
Pod network can.

```sh
ID=$(curl -s -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"env","tag":"v1"}' $DEVPOD/api/devpods/alice-train/snapshots | jq -r .id)
curl -N -H "Authorization: Bearer $TOKEN" $DEVPOD/api/snapshots/$ID/progress
```

### What is in the image

A snapshot is the container's own filesystem. What is mounted into a DevPod is not in it: the shared home, the supervisor's programs (`/opt/devpod`), its keys and tokens (`/etc/devpod`), and what it writes while the DevPod runs (`/run/devpod`: its log, the session audit's files). What the platform leaves behind is a few empty directories where those were mounted, and the shell profile scripts in `/etc` (`/etc/profile.d/devpod*`, `/etc/fish/conf.d/devpod.fish`, a line in `/etc/zprofile`), which do nothing where `/opt/devpod` is not.

The image's command is the base image's (entrypoint, command, working directory), so it starts anywhere as the base image does. On nodes that run Docker the image's environment and labels are the container's — the job's and Kubernetes' variables among them — which a commit there cannot take back; on containerd nodes they are the base image's.

## Common calls

```sh
# list
curl -H "Authorization: Bearer $TOKEN" $DEVPOD/api/devpods

# create
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"train","image":"ubuntu:24.04","cpu":"4","memory":"8Gi"}' $DEVPOD/api/devpods

# stop / start
curl -X PATCH -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"running":false}' $DEVPOD/api/devpods/alice-train

# delete
curl -X DELETE -H "Authorization: Bearer $TOKEN" $DEVPOD/api/devpods/alice-train

# the manifest as YAML, and saving an edited one back (the spec is replaced;
# name and owner cannot change; the rules are those of creating from YAML)
curl -H "Authorization: Bearer $TOKEN" $DEVPOD/api/devpods/alice-train/yaml          # → {"yaml": "…", "running": true}
curl -X PUT … -d "$(jq -Rs '{yaml: .}' train.yaml)" $DEVPOD/api/devpods/alice-train/yaml   # → {"devpod": …, "rebuild": true}

# the Pod behind it, as `kubectl describe pod` tells it: conditions, each
# container's state and why, volumes ({"pod": null} when stopped)
curl -H "Authorization: Bearer $TOKEN" $DEVPOD/api/devpods/alice-train/pod
```

`cpu` and `memory` are optional. A DevPod created here is named
`<you>-<name>`; DevPods made with kubectl keep whatever name they have.

Errors are JSON: `{"code": "SCOPE", "message": "…", "detail": …}` (when the
cluster refuses a change, the message says why: `update rejected: <reason>`) with the
matching HTTP status (`401` bad or expired token, `403` scope or permission,
`404` not found or not yours, `409` conflict / quota).

## Running a command in a DevPod

`POST /api/devpods/{name}/exec` (scope `shell`) runs a command in a running DevPod through the SSH gateway, for whoever may open a terminal there:

```sh
curl -N -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"argv": ["sh", "-c", "nvidia-smi && echo ok"]}' \
  https://devpod.example.com/api/devpods/alice-dev/exec
{"o":"…"}
{"e":"…"}
{"x":0}
```

- Body: `argv` (one word is a script; several are a command and its arguments), `detach` (start it and return: its output joins the DevPod's own, its exit code is not kept), `stdin` (its input, whole, base64).
- The answer is newline-delimited JSON frames: `o` output, `e` error output, and last `x`, the command's exit code (255: it could not be asked; 130: the caller went away). Output is byte for byte what was written: text as a string, and bytes that are not text as base64 in `ob` / `eb` instead. Empty lines keep the connection alive. An answer that ends with no `x` was cut.
- When the request is dropped the command is sent SIGTERM (what it does with it is its own).
- Refused before any frame: `404` (not yours to enter), `403 FORBIDDEN` (an admin who is no collaborator), `409 NOT_RUNNING`, `429 TOO_MANY_EXECS` (16 at once per person), `503 EXEC_DISABLED` (the console has no web terminal key).
- `POST /api/jobs/{id}/exec?rank=N` is the same in a replica of a job.

A job's own replicas do not use this: they reach each other straight, inside the cluster (see `docs/cli.md`).

## A DevPod without the shared home

Where a cluster mounts each owner's shared home into their DevPods, `spec.home: none` declines it: no home mount, and `HOME` is the image's own. What the DevPod writes is then its container's — a snapshot keeps it — and it sees none of its owner's files. `spec.persistence` (a volume of its own) is unaffected. It needs a controller that knows the field; an older one mounts the home all the same.

## Nodes and reservations

When OIDC sign-in is enabled, the owner of a new basic or Credit reservation
must have an account linked to the configured issuer. This applies to the
console, SSH CLI and personal access tokens, including bookings made on
someone else's behalf. An unlinked owner gets `403 OIDC_BINDING_REQUIRED`.
If the binding cannot be checked, the server returns `503 OIDC_BINDING_UNAVAILABLE`.
Quotes and changes to existing reservations, including extensions and
cancellations, keep their existing permission checks.

`GET /api/nodes` (scope `devpods:read`) lists the nodes a DevPod can be pinned
to: its `labels` (what a DevPod's or a job's `nodeSelector` and node
affinity are matched against), capacity, whether the node is open for reservation, who holds it now
(`held`), the next reservation by someone else (`next`) and whether your own
DevPods may go there (`selectable`). Pin with `"node"` on create or
`PATCH /api/devpods/{name} {"node": "<name>"}` (`""` unpins). A node someone
else holds answers `409 NODE_RESERVED` with `detail {node, user, until}`.

The `labels` shown are the built-in ones (`node-role.kubernetes.io/*`,
`devpod.io/*`, `nvidia.com/gpu.*`, `kubernetes.io/arch`,
`topology.kubernetes.io/zone`) and those the console's
`webui.exposeNodeLabels` names (`--expose-node-labels`): a key, or a prefix
ending in `*` (`*` alone: every label). Every user who can see the node sees
them.

```sh
# what would a reservation do? (nothing is created)
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"node":"g206","start":"2026-11-12T06:00:00Z","end":"2026-11-12T10:00:00Z"}' \
  "$DEVPOD/api/reservations?dryRun=true"        # → {"willHibernate": 2}

# reserve, extend a started one, release
curl … -d '{"node":"g206","start":"…","end":"…"}' $DEVPOD/api/reservations
curl -X PATCH … -d '{"end":"2026-11-12T12:00:00Z"}' $DEVPOD/api/reservations/<id>
curl -X DELETE … $DEVPOD/api/reservations/<id>
```

Times are RFC 3339 and must fall on the granularity from
`GET /api/reservations/rules`. A period that overlaps someone else's answers
`409 RESERVATION_CONFLICT` with the winner in `detail`.

## Reservations may overlap

A reservation is leave to use a machine up to its share for a time — not a promise of the share. Reservations of one machine may overlap past what it has: two people may each reserve the whole of it for the same hours, and none is refused for the room others hold (one reservation alone still asks no more than the machine has). Those that do not fit beside the others carry `overbooked: true` in `GET /api/reservations`.

- A DevPod pinned to the machine starts at once inside its owner's reservation, up to the share it holds. The console does not judge whether the machine has that free at the moment — other holders, a job or an admin's container may be there, and that does not mean a new container cannot be placed: the scheduler places it, or keeps it waiting until it can. No holder is hibernated for another holder.
- Whoever holds no reservation there is still told and hibernated after the notice, as before, when reservations in force need the room.

## Reservation modes

A cluster's reservable machines are allocated one way at a time: by the
console's own reservations (above; the mode `basic`, which every console
has), or by a reservation mode the console has enabled (`credit`, below). A cluster names its mode in
`Cluster.spec.reservationMode` — on the 集群 page, or with
`PATCH /api/admin/clusters/{name}` `{"reservationMode":"credit"}`
(`"basic"`: the console's own; `""`: the console's default, chart
`reservation.defaultMode`, flag `--reservation-default-mode`). A console of
one cluster uses the default.

- `GET /api/reservations`, `GET /api/reservations/next` and the
  `reservations` / `reservations.mine` socket topics are of the console's
  own reservations' clusters (`mode=basic` is the same); add `mode=<name>`
  for another mode's (a name not enabled: 400). A list is of one mode.
- The console's own reservation routes refuse a cluster of another mode
  with `409 RESERVATION_MODE`.
- A cluster naming a mode the console has not enabled (the mode turned
  off in the chart, a hand edit) has its reservations **paused**: no
  reservation of any store counts there — no permit, no clearing, nothing
  carried out at an end — new ones are refused with `409
  RESERVATION_PAUSED`, and its DevPods run on untouched. `GET
  /api/clusters` shows it as `reservationModePaused: true`. Enable the mode
  again, or choose another one.
- A switch moves no order and refunds nothing: a store's orders count only
  while their cluster uses its mode, and switching back brings them back
  with their pending ends (hibernation included). Drain active
  reservations and resolve future bookings before switching.
- `GET /api/me` lists, in `features`, `reservationModes` (those the
  clusters you see use) and `reservationModesEnabled`.

### Credit

Users book whole hours of CPU cores, GPUs or a whole machine, paid from weekly credits that every credit cluster shares. Enable
it with `reservation.modes.credit.enabled: true` (and `reservation.enabled`)
in the console's chart, then choose `credit` for clusters on the 集群 page
or as `reservation.defaultMode`. For a new installation, apply the CRDs before starting the release
— the clusters CRD (its `reservationMode`), `usercredits` **and**
`usercredithistories`; Helm does not upgrade an installed CRD on its own.

```sh
kubectl apply -f deploy/chart/crds/devpod.io_clusters.yaml
kubectl apply -f deploy/chart/crds/devpod.io_usercredits.yaml
kubectl apply -f deploy/chart/crds/devpod.io_usercredithistories.yaml
```

The console lists credit nodes on `/reservations/credit`. Users manage
their bookings and see grant batches on `/reservations/credit/mine`.
Each booking's details show the charges and refunds for that node.
Each user shares one credit balance across the credit clusters.

Each console replica indexes live credit bookings from its informer:
calendars, permits and what carries reservations out read the index, and
can briefly lag other users' writes — one's own booking is a permit at once
(read from one's account). Balances and quote amounts read the account
directly; a booking, change or end re-checks against the live accounts
under the credit writer lease (`devpod-credit-write-lock`). A new order
never scans historical shards. A retry of an archived order can read its
original rows until the original end time.

#### Upgrading from a release with UserCredit.spec.recent

The old writer copied the last 50 archived transactions to an optional
`recent` cache after verifying the archive. The new writer drops this cache.
Normal archives need no migration. Manually imported entries stored only
in the cache will disappear when the account is updated.

Replace the old WebUI writers together. The new
binary works with the previous schema and ignores the optional cache.
Once all writers are upgraded, apply the updated `devpod.io_usercredits.yaml`
as above. The next account write can remove the old field. Rolling back
the server may leave the old recent-activity display incomplete until its
cache fills again. The original transactions remain in the archive.

#### Credit history and audit

The read-only administrator page at `/admin/reservations/credit` uses
`GET /api/admin/reservations/credit/accounts?q={name}&page=1`. This requires an administrator
and the `admin:read` scope for tokens. The optional case-insensitive search
matches usernames and display names. Each page lists up to ten users in
username order, including those who have never booked. The response
contains `items`, `total`, `page`, `pageSize` and `weeklyUnits`. Each item
includes the username, display name, shared balance, cumulative spending
net of refunds, and unexpired grants. Amounts are in units of 1/512 Credit.
Grants issued before the `issuedUnits` field was added may lack the
original amount. The list uses the controller cache and may briefly lag
writes. Viewing it does not create accounts or persist grants.

`GET /api/reservations/credit/history` returns the holder's current
bookings and pending records first, then committed history in reverse
archive order. Each row includes `entries`, the charges and refunds for its
booking ID, cluster and node in ledger order, without a time cutoff.
Add `active=1` to read only upcoming and in-progress bookings.
The calendar (`GET /api/reservations?mode=credit`) and the console's own
reservation API do not read the archive.

`GET /api/admin/reservations/credit/users/{name}/history` requires an administrator
and the `admin:read` scope for tokens. It returns records for one username,
including orders from clusters that have switched to basic. Each
record contains a per-node `booking` with its ordered events and the
associated debit and refund `entries`. Events snapshot the reservation,
actor, time, allocated payments, charges and refunds. The holder UID and
display name are captured at creation when a User exists. A multi-node
order shares a bookingId. A surviving transaction from a previously pruned
booking can appear in a record with only entries.

On the admin endpoint, `view=bookings` returns compact reservation rows
filtered by the scheduled period, including bookings cancelled before
their start. With `view=entries`, the date range applies to transaction
timestamps instead. Each item groups matching charges and refunds for
one node of an order, or contains surviving entries without a booking.
The range includes `from` and excludes `to`. Omit `view` for the full audit
records described above.

Both history views support `node`, `cluster`, `from`, `to`, `limit` and an opaque
`cursor`. Personal history defaults to 10 records per page and caps requests
at 10. Admin history defaults to 50 and allows up to 200. Pass `next` unchanged as the
next cursor with the same filters until it is absent. A filtered page
can be empty. Restart paging on a 409 if the live account changed.
The audit endpoint has no time cutoff.

The leader checks for settled bookings every 15 seconds. Each
`UserCreditHistory` shard belongs to one UserCredit UID and archive month
(Shanghai time). A new shard starts at 512 KiB of serialized spec or when
the month changes. An indivisible record larger than this target gets its
own shard. The WebUI appends with a resourceVersion check. The account
stores the planned IDs, target offset and checksum before the append.
After read-back verification, one account update advances the published
record count and removes the corresponding source rows. Failures leave
the source available for retry, including across restarts. A mismatching
suffix blocks publication and logs a warning. Never remove an account,
a pending plan or a shard to resolve an archive failure.

The archive has no expiry, automatic deletion or owner reference. Retain
and back up both CRDs and their objects together. Avoid mixed-version
writers and rolling back to a binary that predates this format. Existing
settled rows migrate automatically when Credit is enabled. Data already
pruned by earlier versions and pre-upgrade edits cannot be recovered.

#### Credit policy and booking

`GET /api/reservations/credit/rules` gives the server time, `creditHours`
and `clusters`, the credit clusters you reach.
The `creditPolicy` object reports the deployed `weeklyUnits`, `validityDays`,
`priorityAdvanceSeconds`, `openAdvanceSeconds` and Shanghai clock hours
(0–23) for `workingStart`, `workingEnd` and `dailyOpen`.
Each hour lists its start, a `working` boolean, priority and open booking
times and the full hourly prices in units for GPU, CPU and whole-machine
reservations. An hour in progress also includes a `remaining` object with
`gpuUnits`, `cpuUnits` and `wholeUnits` estimated at the server's `now`.
The calendar covers at least four Shanghai calendar days and extends
through the configured priority window.

`GET /api/reservations/credit/available` requires `reservations:read` and
searches for partial bookings in all accessible Credit clusters. Use
`GET /api/clusters/{cluster}/reservations/credit/available` for one cluster.
Pass `resourceType` (`partial-cpu` or `partial-gpu`), `quantity` (4–32 cores or
1–4 GPUs), `start` and `end` (RFC 3339 whole hours) and `hours` (positive
integer duration within that interval). Each match requires a single node
for the entire duration and excludes the caller's overlapping partial
bookings across clusters. The response includes `asOf`, `timezone`,
`balanceUnits`, `resourceType`, `quantity` and `matches`. Each match contains
`cluster`, `start`, `end`, `channel`, `costUnits` and `chargeUnits`. The query
estimates charges at the server clock and holds no capacity.

Use `GET /api/reservations/credit/account?entries=live` for the current
balance, grants and unarchived transactions without reading history shards.
For older clients, `GET /api/reservations/credit/account` still returns
`entries` for the past 90 days, combining unarchived transactions with up to
50 archived ones read from committed history, newest first.
`totalUsedUnits` is the user's cumulative booking
charges across all credit clusters minus actual refunds. It includes
upcoming bookings already paid for and excludes unused credits that expired.
The API reads the counter directly from `UserCredit.spec.totalUsedUnits`.
Charges and refunds update it in the same write as the booking. Archiving
leaves it unchanged. Existing accounts start at zero without
a historical backfill. Update the UserCredit CRD before deploying this version.
One Credit equals 512 units. The default grant is 25 Credits
every Monday at 00:00 in Asia/Shanghai. Each grant expires after 28 days.
Prices per hour on weekdays from 10:00 to 21:00 are 1 Credit for a whole
machine, 0.75 for all GPUs and 0.25 for all CPUs. Other hours cost a quarter
of those prices. See `reservation.modes.credit` in the chart for the settings.

You can book the current hour using its original start and end. The server
charges for the fraction left at submission, rounding each machine's added
resources together to the nearest 1/512 Credit (half up). For example,
booking 12:00–14:00 at 12:20 on a weekday costs 341 units for the first
hour and 512 for the second at the default whole-machine rate. An upgrade
from GPU to whole adds only the remaining CPU cost. The prorated price
has a minimum of one unit per machine. A priority booking pays at least
that amount. An open booking still spends only the available balance,
which can be zero. Started hours remain non-refundable.

Send the following body to `POST /api/reservations/credit/quote` for a preview.
Use RFC 3339 times aligned to whole hours. The end is exclusive.
Credit reservations require a nonblank `purpose` of up to 200 characters
on one line. You can preview prices before entering it. Refresh the quote
after entering or changing the purpose. A PATCH may keep the existing
purpose by omitting the field. The console's own (basic) reservations still allow a blank purpose.

```json
{
  "targets": [{"cluster":"a","node":"gpu-01"},{"cluster":"b","node":"gpu-01"}],
  "resourceType": "gpu",
  "purpose": "Inference benchmark",
  "start": "2026-12-22T13:00:00+08:00",
  "end": "2026-12-22T14:00:00+08:00"
}
```

- Submit the same body to `POST /api/reservations/credit/book` with a fresh
  `requestId` and the returned `quoteId`. Reuse the request ID on retry.
  For a quote with `prorated: true`, the server accepts a lower cost at
  submission if the order, account version, balance, channel and refund
  are unchanged. On `QUOTE_CHANGED`, refresh and confirm again. Quotes
  hold no capacity. The server checks all nodes again and commits the
  entire order and debit in one update to the user's `UserCredit` object.
- For full bookings, the resource type is `gpu`, `cpu` or `whole`. CPU-only machines accept
  only `cpu`. On a GPU machine one GPU and one CPU booking can coexist.
  A whole machine booking excludes both. Overlap on the same resource
  returns `409 RESERVATION_CONFLICT`. Access rules, end-of-reservation
  hibernation and normal DevPod quotas still apply. A user with only a
  full CPU booking on a node cannot start a DevPod requesting GPUs there.
  A simultaneous GPU booking by the same user on that node permits GPU use.
- For a partial booking, use exactly one target with only a cluster, for
  example `"targets":[{"cluster":"a"}],"resourceType":"partial-cpu","quantity":4`.
  In a single-cluster console use `"targets":[{}]`. Choose an integer number
  of CPU cores (4–32 at one unit per core-hour) or GPUs (`partial-gpu`,
  1–4 at 64 units per GPU-hour). Both use the same hourly rate all week.
  Current-hour proration, booking windows and refund percentages still apply.
- The server tries accessible reservable nodes in name order, selecting the
  first one that fits every hour. A partial booking excludes any full
  booking on that node. Users may hold one partial booking at a time
  across Credit clusters and full bookings on other nodes.
  The response includes the assigned node, quantity, `cpu` and `gpu`.
  For active and upcoming bookings, `memoryMiB` is calculated from the
  node's current allocatable resources and the booked quantity. It is
  omitted when the node's resources are unavailable. Neither the ledger
  nor the archive stores this value. No CRD update is needed for partial
  bookings.
- The chart setting `reservation.modes.credit.partialRatio` (server flag
  `--credit-partial-ratio`, default 0.8) sets the share of allocatable
  CPU and memory available for partial bookings. Round the CPU pool
  down to whole cores. CPU orders receive proportional memory based on
  the node's total allocatable cores, with no GPU access. GPU orders get
  the fraction of both pools corresponding to their share of all GPUs.
  Admission counts exact GPU fractions. Individual limits round up to
  whole cores and MiB.
- Running DevPods on the assigned node share the owner's booking limits.
  The server recalculates the memory allowance when checking a DevPod
  or carrying it over to the next booking. Starts require current node
  resources. Existing container limits do not change automatically.
  Missing CPU and memory limits are filled at startup from the remaining
  booking and cluster quotas and stored on the DevPod. Explicit limits
  above the remaining share return `409 PARTIAL_QUOTA_EXCEEDED`.
  The four-core minimum applies only to the booking.
- Before a partial booking begins, edit its hours, purpose, partial
  resource type or quantity on the assigned node. Added quantities cost
  the difference and removed quantities follow the refund rules. Once
  started, only early release is allowed. Include `expectedQuantity` with
  the other DELETE guards to detect a size change.
- A sufficient balance pays full price in the priority window, normally
  24 hours ahead of each hour. At 18:00 on Thursday, Friday and Saturday,
  priority booking extends to Saturday 21:00, Sunday 21:00 and Monday
  10:00 respectively. Insufficient balance uses the open window and
  spends the remaining balance. Working hours open two hours ahead.
  Off-peak hours open at 18:00 for that night, through 21:00 the next
  day on Friday and Saturday. Early submissions receive `WINDOW_CLOSED`.
- To change one node, include its reservation `id` and a single target in
  the quote. Send changes and the quote ID to
  `PATCH /api/reservations/credit/bookings/{id}`. Use `DELETE` on the
  same path to release it. For a refund preview, request a quote with
  the reservation ID, its single target and `"release":true`. The owner
  receives `refundUnits`. To guard against a stale confirmation, send
  `expectedPhase`, `expectedStart`, `expectedEnd` and `expectedResourceType`
  as query parameters on DELETE. A mismatch returns `409 RESERVATION_CHANGED`.
  Each removed hour returns its actual payment
  to the original, still valid grants. Refunds are 100% at least two
  hours ahead, 75% closer to the start and zero once the hour starts.
- The console's own `POST /api/reservations` refuses a credit cluster
  (`409 RESERVATION_MODE`). The CLI provides `credit` (docs/cli.md).

## An admin's pinned DevPod

An admin's own DevPod **pinned** to a machine starts at once — not through the queue — whatever is reserved there, and no reservation clears it. Not pinned, it waits in line as anyone's.

## A cluster's environment

Clusters differ a little — where the models are, which network card to
use. An admin keeps such things with the cluster as variables, and what
runs there is given them by its environment, so that what is submitted
need not know where it lands.

- **Kept**: `PATCH /api/admin/clusters/{name}` `{"env": [{"name": "MODEL_DIR",
  "value": "/mnt/models"}, …]}` (the whole list; the 集群 page edits it). A
  console of one cluster has no Cluster objects: its own setting,
  `--cluster-env NAME=VALUE` (chart `webui.clusterEnv`). Every user may
  read it (`GET /api/clusters` → `env`; `GET /api/me` → `clusterEnv` in a
  console of one cluster): it is not for secrets.
- **Given to a DevPod** when it is placed — created running, started,
  moved — into every container, as the cluster's environment is then: one
  that keeps running keeps what it has. What the console put in is noted
  on the DevPod (`devpod.io/cluster-env`) and taken out again before the
  next placing; a variable its owner has since given another value is
  theirs and stays.
- **Given to a job's ranks** when they are made, of the cluster each rank
  runs in. What the DevPod a job is made from was given of its own
  cluster is not carried along, nor what the submitting shell has only
  of it (`--export ALL`).
- **In what is mounted**: `$(NAME)` in a volume's `hostPath.path`, an NFS
  volume's `server` and `path`, and a mount's `mountPath` and `subPath`
  is the cluster's variable — `hostPath: {path: $(MODEL_DIR)}` mounts the
  models from wherever each cluster keeps them. The DevPod's own spec
  keeps the `$(NAME)`; the console says the cluster's variables on it
  when it places it (`devpod.io/cluster-vars`) and the cluster's
  controller fills them in when it makes the Pod — so this needs that
  controller to be of this version. The access rules judge the path it
  comes to; a name the cluster does not have stays as written and is then
  refused as no absolute path.
- **Lowest of all**: a variable the DevPod, the job (`--env`), the role or
  the platform (`RANK`, …) sets itself stands.
- **An option, on unless declined**: `spec.clusterEnv: none` on a DevPod
  (a role's document too); for a job `"clusterEnv": "none"` in the request
  (`job submit --no-cluster-env`), else as what it is made from says.
  Declining needs the cluster's controller to know the field: an older
  one, rewriting the DevPod, drops `spec.clusterEnv` and the variables are
  given after all (as it mounts the home in spite of `spec.home: none`).

## Scheduling rules

Where a DevPod or a job's rank may go is the cluster's own scheduler's
judgement. The console runs the kube-scheduler's plugins (of Kubernetes
1.36) over a copy of each cluster — its machines and every Pod on them,
with what the queue has planned placed and what will have ended taken
away — and places nothing where the scheduler would not take it. So a
Pod's own rules are honoured as Kubernetes honours them: node affinity
and selectors, taints and tolerations, host ports, resources (memory
too), pod affinity and anti-affinity, required and preferred, and
topology spread constraints. Of the machines a rule allows, a preferred
rule's score is the first thing the queue weighs. A job's rank is judged
without its cores: those are the queue's to count, and a rank started
asks Kubernetes for what the other Pods there leave it.

- **A user's rules see only their own Pods.** Every DevPod and rank is
  in one namespace; each term of a user's pod affinity, anti-affinity and
  topology spread is narrowed to their own Pods (`devpod.io/owner`) when
  the Pod is made. The YAML as written is unchanged. An admin's rules
  stay as written.
- **"Beside this job's prefill"** is written `matchLabelKeys:
  [devpod.io/job]` with `labelSelector: {matchLabels: {devpod.io/job-role:
  prefill}}`: a rank carries `devpod.io/job`, `devpod.io/rank` and, in a
  job of roles, `devpod.io/job-role` and `devpod.io/role-index` (its
  number in its role, from 0); a DevPod `devpod.io/devpod` (its name);
  every Pod the labels of its own `spec.pod.metadata`. "Each store beside
  the prefill of its own number" is `matchLabelKeys: [devpod.io/job,
  devpod.io/role-index]`; "beside prefill 1" names it,
  `{devpod.io/job-role: prefill, devpod.io/role-index: "1"}`. `matchLabelKeys` and
  `mismatchLabelKeys` are resolved when the Pod is made, so they work on
  clusters older than 1.31 too.
- **Namespaces**: a term may name only the DevPods' namespace; one with
  other `namespaces` or a `namespaceSelector` is refused at submit,
  `400 NAMESPACE_RULES` (admins excepted).
- **What cannot be judged** is refused, `400 UNJUDGEABLE`: claims of
  dynamic resources (`resourceClaims`) and a `schedulerName` other than
  the default.
- **A cluster's version**: a Pod is judged as that cluster will see it —
  a field its API server does not keep is dropped first, and the plugins
  behave as that version's defaults say.
- **A cluster's controller** must narrow the rules: a DevPod or job with
  rules about other Pods for a cluster whose controller (and agent) is
  older is refused, `409 CONTROLLER_TOO_OLD`; a job of a partition starts
  only in its clusters that narrow them.
- **A DevPod pinned by hand** that its rules keep off that machine (a host
  port taken, anti-affinity, a spread) is refused when it starts, `409
  SCHEDULING_RULES`, with the scheduler's words in `detail.scheduler`.
  Room alone is waited for, as before. With the queue off, a DevPod the
  scheduler takes on no machine now for its rules is refused the same way.
- **Waiting**: what only rules about other Pods keep off every machine now
  — affinity to Pods not there yet, anti-affinity to Pods that are — waits
  with the reason `rules` and the scheduler's words (`detail.scheduler`,
  "0/5 nodes are available: 2 node(s) didn't match pod affinity rules,
  …"; a job of roles names the role, "store: 0/5 …"). It holds no machine
  and no one behind it, is promised no time, is not the head of the line
  and stops nobody, and is judged again each round. Nobody is stopped for
  a job that the room so made would not let in.
- **Several together**: the roles of a job, and the DevPods of a config of
  several documents, are placed in an order where one whose required pod
  affinity names another's Pods comes after it; the rest as written.
- **The agent's reading rights**: to see what the scheduler sees, the
  agent's role (and a console of one cluster's) reads Pods, Nodes,
  Namespaces, PersistentVolumeClaims and PersistentVolumes, and
  StorageClasses, CSINodes and CSIDrivers. An agent not yet given those
  blinds only the plugins that need them: a Pod those have nothing to say
  of (no claims, no namespaceSelector) is judged by the rest; one they
  would judge waits, saying that cluster's agent must be updated first. A
  console (or agent) whose role cannot yet read Pods and Nodes of every
  namespace places in that cluster as before, without the scheduler's
  judgement, and says so in its log (`sched_view_unreadable`) until it
  can.

## Access rules: read-only

An access rule's effect (`GET`/`PUT /api/admin/access`) is a deny
(`{"allow": false}`), an allow with what comes with it, or
`{"allow": true, "readOnly": true}`: those the rule holds for **see** the
machine — in `GET /api/nodes` (with `"access": "view"`, not selectable), in
`GET /api/cluster` (with its holders, and `"readOnly": true`), its
reservations in `GET /api/reservations` — and may not **use** it: pinning a
DevPod there, starting one there, or reserving it answers `403 READ_ONLY`;
the queue places nothing of theirs there; its cards are not counted free
to them (`GET /api/jobs/free`). The privileges,
host paths and `needsReservation` beside `readOnly` are ignored.

## The socket

`GET /api/ws` is a WebSocket: one connection on which a client subscribes
to **topics**. A topic is a GET of this API that the console answers again
whenever its answer changes — the same JSON, whole, each time — so a page
(or a script) is told of a change without asking.

A topic is its request, made by the console as you: it needs the scope its
request needs, shows what its request would show you and nothing more, and
ends with the error its request would give (not found, forbidden, your
session over).

Messages are JSON text frames.

From the client:

    {"op":"sub","id":"1","topic":"job","params":{"id":"k3f9a"}}
    {"op":"unsub","id":"1"}
    {"op":"ping"}

`id` is yours to choose; a `sub` with an id in use takes the place of the
one before. A connection holds at most 32 subscriptions.

From the console:

    {"op":"hello","now":"2026-12-01T08:00:00Z"}      first: its clock
    {"id":"1","data":{…}}                             a topic's answer, at once and again when it differs
    {"id":"1","error":{"status":404,"code":"NOT_FOUND","message":"…"}}   the subscription is over
    {"id":"2","event":"line.0","text":"step 10"}     a stream topic's event
    {"id":"2","behind":true}                         events were dropped for you: read from the tail again
    {"op":"pong"}

| Topic | Params | Is the answer of | At most every |
|---|---|---|---|
| `jobs` | `mine`, `states[]`, `q`, `owner`, `cluster`, `partition` | `GET /api/jobs?…&limit=50` (the first page) | 0.3 s |
| `job` | `id` | `GET /api/jobs/{id}` | 0.3 s |
| `job.wait` | `id` | `GET /api/jobs/{id}/wait` | 0.3 s |
| `job.output` | `id`, `ranks` (`"all"` or a rank), `tailLines` | `GET /api/jobs/{id}/logs?rank=…&follow=1&cr=1`, its events passed on (`line`, `cr`, `nl`, `part`; of all ranks `line.<rank>` …); ends `ENDED` when the stream does, `NOT_LIVE` for a job that has ended | — |
| `cluster` | — | `GET /api/cluster` | 1 s |
| `reservations` | `from`, `to` (RFC 3339) | `GET /api/reservations?from=&to=` | 1 s |
| `reservations.mine` | — | `GET /api/reservations/next` | 1 s |

Every answer is worked out again at least every 10 s, whether or not a
change was heard. A reader that does not read gets the latest answer when
it does, not a queue of old ones. A socket lost is opened again by the
client, which subscribes anew: first answers bring it up to date.

`GET /api/reservations/next` is your own: `current` (the reservation you
are in, with `atEnd`: your DevPods its end hibernates) and `next` (with
`clears`: what its start will clear, and when).

## Saved configs

A config is a DevPod manifest kept as text, with variables. Its name is
`<owner>-<id>`. The owner changes it; users it is shared with (`sharedWith`) and
— when it is `public` — every signed-in user may read it and launch from it.
A config you may not see answers `404`. Admins see every config and may delete
one, take it off the public list (`PATCH {"public": false}`) or mark a public
one official (`PATCH {"official": true}`; official configs are listed first,
`?scope=official` lists them alone), nothing else. Taking a config off the
public list also takes away its official mark. A config's text is at most
256 KiB.

| Variable | Meaning |
|---|---|
| `${VAR}` | must be given |
| `${VAR:-default}` | optional; the default ends at the first `}` and is also used for an empty value |
| `$${` | a literal `${` |
| `${OWNER}` | whoever launches (filled by the server) |
| `${NAME}` | the DevPod's full name: you give the short name, your prefix is added |
| `${NODE}` | a node; given as `nodes`, one DevPod per node |
| `${INDEX}` | the DevPod's number in the launch, from 0 (filled by the server) |
| `${COUNT}` | how many the launch creates (filled by the server) |
| `${LEADER}` | the full name of number 0 — every DevPod reaches the others by name, so this is a `MASTER_ADDR` (filled by the server) |

A name is `[A-Z][A-Z0-9_]*`; any other `${…}` (a shell's `${home}`) is left as
it is. Values are single-line text of at most 1024 bytes.

```sh
# save (id + title + the YAML), share, publish
curl … -d '{"id":"sglang","title":"SGLang 8 GPUs","content":"apiVersion: …"}' $DEVPOD/api/configs
curl -X PATCH … -d '{"sharedWith":["alice","bob"]}' $DEVPOD/api/configs/star-sglang
curl -X PATCH … -d '{"public":true}' $DEVPOD/api/configs/star-sglang

# list (scope=mine|shared|public; default: all three), read one with its variables
curl … "$DEVPOD/api/configs?scope=public"
curl … $DEVPOD/api/configs/star-sglang

# launch: one DevPod per node, named <me>-sg-0, <me>-sg-1
curl … -d '{"vars":{"NAME":"sg"},"nodes":["m602","m603"]}' $DEVPOD/api/configs/star-sglang/launch
# a config without ${NODE} takes a count instead (default 1, at most 32)
curl … -d '{"vars":{"NAME":"w","IMAGE":"debian:12"},"count":3}' $DEVPOD/api/configs/star-plain/launch
```

Launching needs `configs:read` and `devpods:create`. Each DevPod is created
exactly as `POST /api/devpods` with that YAML would create it, as you: the same
quota, node and manifest rules. With several, the name gets `-<index>` unless
the config uses `${INDEX}` itself.

Each DevPod records where it came from: the label `devpod.io/config` (the
config's name) and the annotations `devpod.io/config-hash` (of the text it was
made from) and `devpod.io/config-vars` (the values given, and `NAME`'s). Several
at once form a group: the label `devpod.io/group` (`<you>-<short name>`, or the
name of number 0 when the config has no `${NAME}`) and the annotations
`devpod.io/group-index`, `devpod.io/group-size` and `devpod.io/group-leader`.
The answer then also carries `"group"`. A launch whose group you still have
DevPods of is refused (`GROUP_TAKEN`).

A config may say what its variables are (`"variables": [{name, description?,
type?, options?}]` when saving): `type` is `string` (the default), `int`,
`choice` (one of `options`), `node` or `image`. A value that is not of its
type fails the launch with `BAD_VALUE`.

The launch is checked as a whole first. The answer is `{"items": [{index, name,
node, ok, code, message}]}` with:

| Status | Meaning |
|---|---|
| `200` | every DevPod was created (or, with `"dryRun": true`, would be — each item then carries its `yaml`) |
| `422` `LAUNCH_REJECTED` | at least one could not be created; **nothing was**. The failing items say why (`QUOTA_EXCEEDED`, `NAME_TAKEN`, `DUPLICATE_NAME`, `BAD_NAME`, `BAD_VALUE`, `GROUP_TAKEN`, `NODE_RESERVED`, `BAD_REQUEST` for YAML the values broke, …) and carry their `yaml` |
| `207` | the check passed but a write failed meanwhile; the others were created and are not undone |
| `400` `BAD_VARIABLES` | a variable is missing or unknown (`detail` names them), or a value is not single-line text |

### Checking a config before saving it

`POST /api/configs:check` with `{content, variables?, vars?}` (scope
`configs:write`) renders the text with example values — the ones given in
`vars`, else the text's defaults, else one of each variable's type — and puts
it through what you may write in a DevPod: fields that exist, nothing that
reaches Secrets or a service account token, no Kore annotations unless you are
an admin, a valid name. It answers `200` with `{"problems": [{line?, code,
message}]}` (`BAD_VARIABLES`, `BAD_YAML`, `FORBIDDEN_CONTENT`, `BAD_NAME`); an
empty list means none. Quota, free nodes and taken names are the launch's to
check.

### Rebuilding a DevPod from its config

`POST /api/devpods/{name}/rebuild-from-config` (scopes `devpods:update` and
`configs:read`) renders the config the DevPod came from, as it is now, with the
values recorded at launch (its group number, size and leader too), and saves it
the way `PUT /api/devpods/{name}/yaml` does: the same checks, and a running
DevPod's Pod is recreated if its definition changes. `{"dryRun": true}` only
answers `{yaml, rebuild}`. `409` with `CONFIG_GONE` (no config, or it is no
longer yours to see), `CONFIG_VARS` (the recorded values no longer fit the
config's variables; `detail` names them) or `CONFIG_RENAMES` (the config now
gives another name). `GET /api/devpods/{name}` says `configOutdated: true` when
the config has changed since — only when you may see that config.

## Several clusters

A console can manage several clusters (`GET /api/clusters` lists them: name,
whether its agent is connected, what it offers). Users, tokens and saved
configs belong to the console; DevPods, nodes, reservations and snapshots
belong to a cluster, and a request says which:

```sh
# any path, in one cluster — or the plain path with ?cluster=
curl -H "$auth" $base/api/clusters/mulan/devpods
curl -H "$auth" "$base/api/nodes?cluster=mulan"
curl -H "$auth" -X POST $base/api/clusters/mulan/devpods -d '{"name":"x","image":"ubuntu:24.04"}'
curl -H "$auth" -X POST $base/api/clusters/mulan/configs/me-sg/launch -d '{"vars":{"NAME":"sg"}}'
```

- Lists without a cluster cover every cluster, each item carrying `cluster`:
  `GET /api/devpods` (and its `?watch=true` stream, whose events carry
  `cluster`; and the admin list, live rows and search), `GET /api/nodes`,
  `GET /api/admin/nodes`, `GET /api/reservations` and `GET /api/snapshots`.
  The `pods` of the DevPod list are keyed `<cluster>/<name>`. The live
  overview's nodes and attention items carry `cluster` too, and
  `GET /api/clusters/<c>/admin/live/overview` answers that cluster's own
  numbers (KPI, users, nodes, attention). Every audit and telemetry
  record says the `cluster` of its DevPod, as written by the gateway (a
  session and what it records; a session also says its `gateway`) or the
  console (telemetry, its alerts); audit lists asked through
  `/api/clusters/<c>/audit/…` (or with `?cluster=<c>`) hold that
  cluster's rows only. Narrowing to
  one cluster is the caller's choice: name it in the path, or filter the
  items (the console does the latter, with its cluster filter).
- A path naming a DevPod (`/api/devpods/{name}…`) without a cluster finds it
  among your DevPods of every cluster. The same name in two clusters is
  `409 AMBIGUOUS_CLUSTER`, with `detail: [{cluster, name}, …]`.
- Anything else that is a cluster's and was not told one is
  `400 CLUSTER_REQUIRED`, with the cluster names in `detail`.
- Quotas are counted per cluster.
- While a cluster's agent is away, reads answer its last known state with the
  header `X-DevPod-Stale-Since` (the list also has `stale: {cluster: since}`),
  and changes are `503 CLUSTER_OFFLINE`.

With one cluster registered, or a console that manages only the cluster it
runs in, none of this is needed: the plain paths mean that cluster.

Admins register a cluster with `POST /api/admin/clusters {name, displayName?}`,
which answers a join token once (and the command to run in the new cluster);
`POST /api/admin/clusters/{name}/token` issues a new one and withdraws the
agent that had joined; `PATCH` takes `displayName`, `paused`, `defaultQuota`;
`DELETE` stops managing it (its DevPods stay).

### One gateway for several clusters

A gateway can serve every cluster the console manages (`GET /api/gateways`:
where to connect by SSH, the port-link domain). Admins register one with
`POST /api/admin/gateways {name, displayName?, sshAddress?, httpBaseDomain?,
httpSuffix?, httpPort?, agentAddress?}` (a join token, once, as for a cluster),
edit it with `PATCH` (the same fields, and `paused`), and point a cluster at it
with `PATCH /api/admin/clusters/{name} {gateway}`; a cluster that names none
uses the only gateway there is, or the console's own settings.

The login on such a gateway is `<user>+<devpod>[+<cluster>]`. The cluster can
always be written, and has to be when two clusters have a DevPod of that name
you may log in to — the gateway then says so, once your key was accepted.
`GET /api/me` gives, per cluster (`clusters.<name>.ssh`), the address and the
cluster to put in the login; port links (`…/http`) are on that gateway's domain.

## Without a token: the CLI over SSH

`ssh <user>+devpod@<gateway> <command>` runs the same operations authenticated by
your SSH key — see [cli.md](cli.md).

## Registry credentials

Save credentials for an image registry once; they are then used to pull
private images into your DevPods and to push snapshots to that registry.

| Call | Notes |
|---|---|
| `GET /api/me/registries` | `{"items":[{"host","username","pending"}]}`; `pending` = not stored yet |
| `PUT /api/me/registries/{host}` | `{"username","password"}`; `host` is `registry[:port]`. Answers the list |
| `DELETE /api/me/registries/{host}` | 204; 404 when not saved |

Docker Hub is one registry: `docker.io`, `index.docker.io` and
`registry-1.docker.io` all name it. Credentials reach Pods created after
they are saved; running DevPods are not restarted. A token limited to
specific DevPods cannot use these calls.

A DevPod written as YAML by a non-admin cannot refer to Secrets (volumes,
environment, image pull secrets — `400 SECRET_REFERENCE` with the field
path) or use a service account token (`400 SERVICE_ACCOUNT`).
