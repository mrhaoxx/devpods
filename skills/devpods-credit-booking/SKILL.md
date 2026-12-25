---
name: devpods-credit-booking
description: Find available CPU, GPU, or whole nodes in DevPods Credit clusters, inspect bookings and balance, and quote, submit, change, or release Credit reservations through the DevPods REST API.
---

# DevPods Credit Booking

Run `python3 <skill-dir>/scripts/devpods_credit.py <command>` using the directory containing this file. The helper prints JSON and uses the Python standard library. Read [the API reference](references/api.md) for exact command examples, request bodies, and error handling.

## Connect

Use the console origin shown in the booking page's **预约 Skill** dialog. Set `DEVPOD_URL` to that origin or pass `--base-url` before the command. Use only a token issued by that deployment.

Use the existing `DEVPOD_TOKEN` from the local environment or secret store. If the user has already configured `~/.config/devpods/token.env`, source it in the shell that calls the helper. Keep the token out of output, CLI arguments, and repo files. If it is missing, guide the user to **账号与凭证 → 访问令牌** in the target console. Use `devpods:read` for nodes, `reservations:read` for calendar, balance, and history, and `reservations:write` for quotes and booking changes. A token limited to individual DevPods cannot call these reservation routes.

## Read and find capacity

- Use `nodes` to get visible Credit node names and capacities, `calendar` for active and upcoming reservations, `balance` for the user's shared Credit balance, and `history` for the user's past and current bookings. Use `displayName` when present, otherwise use `user`.
- Use `available --start … --end … --resource gpu|cpu|whole` for a specific period. Add `--hours N` to search for N consecutive hours within a wider window, `--count N` for an N-node order, and optional cluster or GPU filters. Select from candidates using the exact cluster and node names. A candidate is a calendar and price estimate. Quote the selected targets together to verify the order.
- Use whole-hour times with an explicit offset. Resolve relative dates against the console clock in `rules` and state the timezone when presenting results. GPU only reserves all GPUs on the node, CPU only reserves all CPUs, and whole reserves both. CPU and GPU bookings can share a node. A CPU-only node accepts `cpu`.
- Compute prices in integer units and divide by 512 for display in Credit. The server uses the whole order's cost to pick the channel. Sufficient balance uses the priority window. Insufficient balance uses the open window and charges the remaining balance. Use the deployment's returned prices and openings.

## Quote and act

1. Use `quote` with the exact targets, period, resource type, and purpose intended for a new booking. Take the purpose from the user's workload details. If it is unclear, ask. The purpose is one nonblank line up to 200 characters.
2. Present or check the quote against the user's authorized terms, including nodes, times, purpose, channel, and actual charge. A request to search or quote authorizes reads. Submit a booking only when the user's authorization covers the order. If material terms change, show the refreshed quote and get authorization for the change.
3. For `book`, pass the same order, its `quoteId`, and a newly generated `requestId` for this order. Keep the request ID and original arguments available for an ambiguous network failure. To retry the same submission, reuse them. On conflict refresh availability. On `QUOTE_CHANGED`, obtain a fresh quote before proceeding.
4. To change or release a reservation, first identify its **per-node `id`** from the caller's calendar or history. Confirm which nodes are included in a multi-node order. Quote an edit before `change`. Use `quote --release` to preview the refund before `cancel`, and pass the observed phase, time range, and resource type to guard against stale state. If the state changed, read the booking again before retrying.

Report the result only after the API confirms it. For a successful booking, include the node IDs, period, and actual charge. An availability result or quote does not hold capacity.
