# DevPods Credit REST API

## Routes and permissions

Use `Authorization: Bearer $DEVPOD_TOKEN` over HTTPS. The helper reads the token from the environment and rejects redirects. Use an existing authorized token for the target console.

| Method and path | Token scope | What it provides |
|---|---|---|
| `GET /api/reservations/credit/rules` | Any valid token | Effective Credit clusters in `clusters`, server `now`, `timezone`, and hourly prices and openings in `creditHours` |
| `GET /api/nodes?cluster=…` | `devpods:read` | Visible nodes, `reservable`, `access`, `gpuModel`, `gpuTotal`, CPU capacity, and readiness |
| `GET /api/reservations?mode=credit` | `reservations:read` | Current and upcoming calendar rows in `items`. Optional filters `cluster`, `node`, `from`, `to` |
| `GET /api/reservations/credit/account?entries=live` | `reservations:read` | Shared `balanceUnits`, grants, use counters, and unarchived transactions |
| `GET /api/reservations/credit/history` | `reservations:read` | Own bookings, including ended and cancelled bookings, with their transactions |
| `POST /api/reservations/credit/quote` | `reservations:write` | Preview a new order, edit or refund |
| `POST /api/reservations/credit/book` | `reservations:write` | Submit targets atomically. The response has one row per node in `items` |
| `PATCH /api/reservations/credit/bookings/{id}` | `reservations:write` | Change a node reservation and return its updated row |
| `DELETE /api/reservations/credit/bookings/{id}` | `reservations:write` | Cancel or release a node reservation. Success is HTTP 204 |

The cluster scope and ordinary access rules still apply. Use the calendar's row `id` for edits and releases. A multi-node order shares a `bookingId` across different row IDs. A calendar can return `jobs` as a separate overlay. Credit booking conflicts are calculated from the Credit reservation rows.

Read history with `cluster`, `node`, `from`, `to`, `active=1`, and `limit` as needed. Personal history caps each page at 10. Pass the response's `next` as `cursor` with the same filters, even after an empty page. Restart paging if a concurrent update invalidates the cursor. Other users' archived bookings require the administrator audit API and an administrator token with `admin:read`.

## Search and quote

Use the directory containing the Skill as `skill_dir`.

```bash
credit=(python3 "$skill_dir/scripts/devpods_credit.py")
"${credit[@]}" nodes --cluster alidev1 --gpu-model H20 --min-gpus 8
"${credit[@]}" available --help
```

```bash
# Find two nodes available together for two consecutive hours.
"${credit[@]}" available --cluster alidev1 --resource gpu --count 2 --hours 2 \
  --start '2026-12-25T18:00:00+08:00' --end '2026-12-26T10:00:00+08:00'
```

Without `--hours`, the helper checks the exact interval. Each match lists nodes eligible for the requested duration, the channel, and the cost and charge for the requested node count. Select the actual nodes before quoting. Availability is derived from server time, hourly openings, live calendar rows, and the balance. The quote and booking endpoints recheck the exact order. Use `chargeUnits` for what will be paid and `costUnits` for full price. The conversion is 512 units per Credit.

Here is a new order body for `POST /api/reservations/credit/quote`.

```json
{
  "targets": [{"cluster": "alidev1", "node": "node170"}, {"cluster": "alidev1", "node": "node174"}],
  "start": "2026-12-25T18:00:00+08:00",
  "end": "2026-12-25T20:00:00+08:00",
  "resourceType": "gpu",
  "purpose": "Run the Qwen inference throughput benchmark"
}
```

The quote response includes `quoteId`, `channel`, `balanceUnits`, `costUnits`, `chargeUnits`, and `refundUnits`. Submit the same order to `/book` with that `quoteId` and a unique `requestId`. Freeze the order arguments and request ID across an ambiguous transport failure. A retry after the original booking period may fall outside the server's replay window. Check the account history if the result is still uncertain.

```bash
order=(--target alidev1/node170 --target alidev1/node174
  --start '2026-12-25T18:00:00+08:00' --end '2026-12-25T20:00:00+08:00'
  --resource gpu --purpose 'Run the Qwen inference throughput benchmark')
"${credit[@]}" quote "${order[@]}"
# Use the returned quote ID and an ID generated for this specific order.
"${credit[@]}" book "${order[@]}" --quote-id "$quote_id" --request-id "$request_id"
```

The times in examples illustrate the required format. Use the date and window requested by the user. For single-cluster consoles that return the empty cluster ID, pass the bare node name as `--target`.

## Change or release a node reservation

Quote an edit with `id`, a single target, and the changed fields. Apply the same changes with `PATCH` and `quoteId`. For an active reservation, its start time is fixed.

```bash
"${credit[@]}" quote --id "$row_id" --target alidev1/node170 --end "$new_end"
"${credit[@]}" change "$row_id" --cluster alidev1 --end "$new_end" --quote-id "$quote_id"
```

For a refund preview, send `{"id":"…","targets":[{"cluster":"…","node":"…"}],"release":true}` to `/quote`. The result includes `refundUnits`. Send the original row's `expectedPhase`, `expectedStart`, `expectedEnd` and `expectedResourceType` as DELETE query parameters.

```bash
"${credit[@]}" quote --release --id "$row_id" --target alidev1/node170
"${credit[@]}" cancel "$row_id" --cluster alidev1 --expected-phase "$phase" \
  --expected-start "$original_start" --expected-end "$original_end" --expected-resource "$kind"
```

## Common API errors

| Result | Handling |
|---|---|
| `401 UNAUTHORIZED` | Check the deployment and the token's validity |
| `403 SCOPE` or `FORBIDDEN` | Report the missing scope or target permission |
| `409 WINDOW_CLOSED` | Check the requested order's window against current rules and balance |
| `409 RESERVATION_CONFLICT` | Refresh the calendar before offering a replacement |
| `409 QUOTE_CHANGED` | Fetch a new quote and surface the changed terms |
| `409 RESERVATION_CHANGED` | Reload the reservation and review its current state before release |

The helper exits nonzero on HTTP or transport failures and prints available error details to stderr.
