#!/usr/bin/env python3
"""Query and manage DevPods Credit reservations with a personal access token."""

import argparse
from collections import defaultdict
from datetime import datetime, timedelta, timezone
import json
import os
import sys
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


CREDIT = "/reservations/credit"
HOUR = timedelta(hours=1)
RESOURCES = ("gpu", "cpu", "whole")


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class APIError(Exception):
    def __init__(self, status, body):
        self.status = status
        self.body = body


class API:
    def __init__(self, base_url, token):
        if not base_url:
            raise ValueError("Set DEVPOD_URL or pass --base-url for the target console.")
        url = urlsplit(base_url)
        local_http = url.scheme == "http" and url.hostname in ("localhost", "127.0.0.1", "::1")
        if (
            not url.hostname or (url.scheme != "https" and not local_http)
            or url.username or url.password or url.query or url.fragment
        ):
            raise ValueError("Use an HTTPS console URL, or HTTP on loopback for local testing.")
        if not token.startswith("dpt_") or any(ch.isspace() for ch in token):
            raise ValueError("Set DEVPOD_TOKEN to a DevPods personal access token.")
        self.base = base_url.rstrip("/") + "/api"
        self.token = token
        self.opener = build_opener(NoRedirect())

    def call(self, path, *, method="GET", params=None, body=None):
        headers = {"Authorization": "Bearer " + self.token, "Accept": "application/json"}
        data = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode()
        query = urlencode({k: v for k, v in (params or {}).items() if v is not None})
        request = Request(self.base + path + ("?" + query if query else ""), data, headers, method=method)
        try:
            with self.opener.open(request, timeout=30) as response:
                return None if response.status == 204 else json.load(response)
        except HTTPError as error:
            with error:
                try:
                    body = json.load(error)
                except (UnicodeError, ValueError):
                    body = {}
            raise APIError(error.code, body if isinstance(body, dict) else {}) from None


def instant(value):
    try:
        result = datetime.fromisoformat(value.replace("Z", "+00:00"))
        if result.tzinfo is not None:
            return result.astimezone(timezone.utc)
    except ValueError:
        pass
    raise ValueError("Use a timestamp with an explicit timezone offset.")


def check_hour(value):
    parsed = instant(value)
    if parsed.replace(minute=0, second=0, microsecond=0) != parsed:
        raise ValueError("Booking start and end must be on whole hours.")
    return parsed


def target(value):
    parts = value.split("/")
    if len(parts) == 1 and parts[0]:
        return {"node": parts[0]}
    if len(parts) == 2 and all(parts):
        return {"cluster": parts[0], "node": parts[1]}
    raise argparse.ArgumentTypeError("Use cluster/node or, on a single-cluster console, node.")


def positive(value):
    result = int(value)
    if result < 1:
        raise argparse.ArgumentTypeError("Expected a positive integer.")
    return result


def purpose(value):
    text = value.strip()
    if not text or len(text) > 200 or len(text.splitlines()) != 1:
        raise argparse.ArgumentTypeError("Enter a nonblank, single-line purpose of up to 200 characters.")
    return text


def key(row, node_field):
    return row.get("cluster", ""), row[node_field]


def candidate_nodes(api, rules, args):
    clusters = rules["clusters"]
    if args.cluster is not None and args.cluster not in clusters:
        raise ValueError("The requested cluster is outside the visible Credit clusters.")
    selected = [args.cluster] if args.cluster is not None else clusters
    if not selected:
        return {"clusters": selected, "items": []}
    nodes = api.call("/nodes", params={"cluster": args.cluster})["items"]
    nodes = [
        n for n in nodes
        if n.get("cluster", "") in selected and n.get("reservable")
        and n.get("access") in ("ok", "reservation")
        and n.get("gpuTotal", 0) >= args.min_gpus
        and (not args.gpu_model or args.gpu_model.casefold() in n.get("gpuModel", "").casefold())
    ]
    return {"clusters": selected, "items": sorted(nodes, key=lambda n: key(n, "name"))}


def calendar(api, args):
    return api.call("/reservations", params={
        "mode": "credit", "cluster": args.cluster, "node": args.node,
        "from": args.start, "to": args.end,
    })


def available(api, args):
    start, end = check_hour(args.start), check_hour(args.end)
    duration = args.hours or (end - start) // HOUR
    if start >= end or duration * HOUR > end - start:
        raise ValueError("The requested duration must fit inside the search window.")
    rules = api.call(CREDIT + "/rules")
    now = instant(rules["now"])
    nodes = candidate_nodes(api, rules, args)["items"]
    resource = args.resource
    nodes = [
        n for n in nodes
        if (resource == "cpu" or n.get("gpuTotal", 0) > 0)
        and (resource == "gpu" or n.get("cpu", {}).get("allocatable", 0) > 0)
    ]
    balance = api.call(CREDIT + "/account", params={"entries": "live"})["balanceUnits"]
    result = {
        "asOf": rules["now"], "timezone": rules["timezone"], "balanceUnits": balance,
        "resourceType": resource, "nodeCount": args.count, "matches": [],
    }
    max_horizon = max(timedelta(hours=72), timedelta(seconds=rules["creditPolicy"]["priorityAdvanceSeconds"]) + HOUR)
    hours = {}
    for row in rules["creditHours"]:
        slot_start = instant(row["start"])
        if start <= slot_start < end:
            hours[slot_start] = row
    if not hours or not nodes:
        return result
    holds = defaultdict(list)
    for booking in calendar(api, args)["items"]:
        if booking["phase"] not in ("Active", "Upcoming"):
            continue
        kind = booking.get("resourceType", "whole")
        if resource == "whole" or kind in (resource, "whole"):
            holds[key(booking, "node")].append((instant(booking["start"]), instant(booking["end"])))
    for first in sorted(hours):
        finish = first + duration * HOUR
        if args.hours is None and first != start:
            continue
        if first + HOUR <= now or finish > end or finish > now + max_horizon:
            continue
        slots = [hours.get(first + offset * HOUR) for offset in range(duration)]
        if any(slot is None for slot in slots):
            continue
        cost = sum(slot[resource + "Units"] for slot in slots) * args.count
        channel = "priority" if balance >= cost else "open"
        window_field = "priorityAt" if channel == "priority" else "openAt"
        if any(instant(slot[window_field]) > now for slot in slots):
            continue
        targets = [
            {"cluster": n.get("cluster", ""), "node": n["name"], "gpuModel": n.get("gpuModel"),
             "gpuTotal": n["gpuTotal"], "ready": n.get("ready")}
            for n in nodes
            if not any(a < finish and max(first, now) < b for a, b in holds[key(n, "name")])
        ]
        if len(targets) >= args.count:
            result["matches"].append({
                "start": first.isoformat(), "end": finish.isoformat(), "channel": channel,
                "costUnits": cost, "chargeUnits": min(balance, cost), "candidates": targets,
            })
    return result


def changes(args):
    result = {}
    for name in ("start", "end", "resource", "purpose"):
        value = getattr(args, name)
        if value is None:
            continue
        if name in ("start", "end"):
            check_hour(value)
        result["resourceType" if name == "resource" else name] = value
    if args.start and args.end and instant(args.start) >= instant(args.end):
        raise ValueError("End time must be after start time.")
    return result


def order(api, args):
    body = {"targets": args.target, **changes(args)}
    if args.command == "book":
        body.update(requestId=args.request_id, quoteId=args.quote_id)
        return api.call(CREDIT + "/book", method="POST", body=body)
    if args.id is not None:
        if len(args.target) != 1:
            raise ValueError("Quote an edit or release for one node at a time.")
        body["id"] = args.id
    elif args.release or not all(field in body for field in ("start", "end", "resourceType")):
        raise ValueError("Supply start, end and resource for a new quote, or an existing --id.")
    if args.release:
        body["release"] = True
    return api.call(CREDIT + "/quote", method="POST", body=body)


def booking_path(booking_id):
    return CREDIT + "/bookings/" + quote(booking_id, safe="")


def change(api, args):
    body = changes(args)
    if not body:
        raise ValueError("Supply a change to the time, resource, or purpose.")
    body["quoteId"] = args.quote_id
    return api.call(booking_path(args.id), method="PATCH", params={"cluster": args.cluster}, body=body)


def cancel(api, args):
    api.call(booking_path(args.id), method="DELETE", params={
        "cluster": args.cluster, "expectedPhase": args.expected_phase,
        "expectedStart": args.expected_start, "expectedEnd": args.expected_end,
        "expectedResourceType": args.expected_resource,
    })
    return {"released": True, "id": args.id, "cluster": args.cluster}


def history(api, args):
    return api.call(CREDIT + "/history", params={
        "cluster": args.cluster, "node": args.node, "from": args.start, "to": args.end,
        "limit": args.limit, "cursor": args.cursor, "active": "1" if args.active else None,
    })


def parser_for_cli():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", default=os.getenv("DEVPOD_URL"))
    commands = parser.add_subparsers(dest="command", required=True)

    def command(name, handler, help_text):
        sub = commands.add_parser(name, help=help_text)
        sub.set_defaults(handler=handler)
        return sub

    def node_filters(sub):
        sub.add_argument("--cluster")
        sub.add_argument("--gpu-model", help="case-insensitive GPU model substring")
        sub.add_argument("--min-gpus", type=positive, default=0)

    def time_range(sub, required=False):
        sub.add_argument("--start", required=required, help="timestamp with timezone")
        sub.add_argument("--end", required=required, help="timestamp with timezone")

    def read_filters(sub):
        sub.add_argument("--cluster")
        sub.add_argument("--node")
        time_range(sub)

    def order_fields(sub, required=False):
        time_range(sub, required)
        sub.add_argument("--resource", choices=RESOURCES, required=required)
        sub.add_argument("--purpose", type=purpose, required=required)

    command("rules", lambda api, _: api.call(CREDIT + "/rules"), "show Credit rules and visible Credit clusters")
    command("balance", lambda api, _: api.call(CREDIT + "/account", params={"entries": "live"}), "show my balance")
    node_filters(command("nodes", lambda api, args: candidate_nodes(api, api.call(CREDIT + "/rules"), args), "list candidate nodes"))
    read_filters(command("calendar", calendar, "list visible active and upcoming bookings"))

    search = command("available", available, "find candidate nodes for an order")
    node_filters(search)
    time_range(search, required=True)
    search.add_argument("--resource", choices=RESOURCES, required=True)
    search.add_argument("--hours", type=positive, help="consecutive hours to find inside the search window")
    search.add_argument("--count", type=positive, default=1, help="number of nodes in one order")
    search.set_defaults(node=None)

    mine = command("history", history, "read a page of my bookings and archived history")
    read_filters(mine)
    mine.add_argument("--limit", type=positive, default=10)
    mine.add_argument("--cursor")
    mine.add_argument("--active", action="store_true")

    for name, help_text in (("quote", "preview a booking, edit, or refund"), ("book", "submit a quoted order")):
        sub = command(name, order, help_text)
        sub.add_argument("--target", type=target, action="append", required=True, help="cluster/node, repeat for multiple targets")
        order_fields(sub, required=name == "book")
        if name == "quote":
            sub.add_argument("--id", help="existing per-node reservation ID")
            sub.add_argument("--release", action="store_true", help="preview a refund for --id")
        else:
            sub.add_argument("--request-id", required=True, help="reuse this ID and the same order if a retry is needed")
            sub.add_argument("--quote-id", required=True)

    edit = command("change", change, "apply a quoted edit to an existing booking")
    edit.add_argument("id")
    edit.add_argument("--cluster")
    edit.add_argument("--quote-id", required=True)
    order_fields(edit)

    release = command("cancel", cancel, "cancel a booking or release one in progress")
    release.add_argument("id")
    release.add_argument("--cluster")
    release.add_argument("--expected-phase", choices=("Upcoming", "Active"), required=True)
    release.add_argument("--expected-start", required=True)
    release.add_argument("--expected-end", required=True)
    release.add_argument("--expected-resource", choices=RESOURCES, required=True)
    return parser


def main():
    args = parser_for_cli().parse_args()
    token = os.getenv("DEVPOD_TOKEN", "").strip()
    try:
        output = args.handler(API(args.base_url, token), args)
    except APIError as error:
        output = {"httpStatus": error.status, "code": error.body.get("code"), "message": error.body.get("message")}
    except (ValueError, URLError, TimeoutError, KeyError) as error:
        output = {"error": str(error)}
    else:
        print(json.dumps(output, ensure_ascii=False, indent=2))
        return 0
    message = json.dumps(output, ensure_ascii=False)
    print(message.replace(token, "[REDACTED]") if token else message, file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
