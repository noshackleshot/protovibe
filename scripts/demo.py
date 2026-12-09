#!/usr/bin/env python3
"""Exercise the local Proto review demo with the isolated launcher credentials."""

import argparse
import fcntl
import gzip
import io
import json
import os
from pathlib import Path
import re
import sys
import tarfile
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener
from uuid import uuid4


ROOT = Path(__file__).resolve().parents[1]
SECRET = ROOT / "data" / "local" / "secrets.json"
FIXTURE = ROOT / "examples" / "review-demo" / "index.html"
SLUG = "orchestration-demo"
API = f"/api/protos/{SLUG}"
PUBLISH_FIELDS = ("slug", "version", "branch", "parent", "url", "version_url")
COMMENT_FIELDS = ("id", "n", "version", "screen", "text", "author", "status", "reply")


class DemoError(Exception):
    pass


class APIError(DemoError):
    def __init__(self, method, status):
        self.status = status
        super().__init__(f"{method} returned HTTP {status}.")


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class LocalAPI:
    def __init__(self, base, token):
        self.base = base
        self.token = token
        self.opener = build_opener(ProxyHandler({}), NoRedirect())

    def request(self, method, path, *, data=None, content_type=None, private=False):
        headers = {}
        if private:
            headers["Authorization"] = "Bearer " + self.token
        if content_type:
            headers["Content-Type"] = content_type
        request = Request(self.base + path, data=data, headers=headers, method=method)
        try:
            with self.opener.open(request, timeout=15) as response:
                return json.load(response)
        except HTTPError as error:
            error.close()
            raise APIError(method, error.code) from None
        except (URLError, OSError, ValueError):
            raise DemoError(f"{method} could not read a response from the local service.") from None


def select(record, fields):
    return {field: record[field] for field in fields if field in record}


def share_path(url, base):
    parts = urlsplit(url)
    if f"{parts.scheme}://{parts.netloc}" != base or not re.fullmatch(r"/p/[\w-]+", parts.path):
        raise DemoError("The service returned an unexpected local share URL.")
    return parts.path


def bundle(variant):
    html = FIXTURE.read_text(encoding="utf-8")
    if variant in {"button", "fix"}:
        anchor = '<a class="open" href="#/detail" data-go="detail">Открыть</a>'
        if html.count(anchor) != 1:
            raise DemoError("Expected one matching review-demo anchor.")
        html = html.replace(anchor, anchor.replace("Открыть", "Посмотреть заявку"))
    if variant == "fix":
        slot = "<!-- DEADLINE_SLOT -->"
        if html.count(slot) != 1:
            raise DemoError("Expected one deadline slot in the review-demo fixture.")
        html = html.replace(slot, "<div><dt>Срок исполнения</dt><dd>10 декабря 2026</dd></div>")
    content = html.encode("utf-8")
    archive = io.BytesIO()
    with tarfile.open(fileobj=archive, mode="w") as tar:
        entry = tarfile.TarInfo("index.html")
        entry.size = len(content)
        tar.addfile(entry, io.BytesIO(content))
    return gzip.compress(archive.getvalue(), mtime=0)


def publish(api, branch, parent, variant):
    manifest = {
        "slug": SLUG,
        "project": "demo",
        "title": "Proto · проверка полного цикла",
        "platform": "web",
        "start": "home",
        "screens": [
            {"id": "home", "title": "Заявки"},
            {"id": "detail", "title": "Карточка заявки"},
        ],
        "branch": branch,
        "note": {
            "seed": "Начальная версия",
            "button": "Уточнена подпись ссылки",
            "fix": "Уточнена подпись ссылки и добавлен срок исполнения",
        }[variant],
    }
    if parent is not None:
        manifest["from"] = parent

    boundary = uuid4().hex
    body = (
        f'--{boundary}\r\nContent-Disposition: form-data; name="manifest"\r\n'
        "Content-Type: application/json\r\n\r\n"
    ).encode() + json.dumps(manifest, ensure_ascii=False).encode("utf-8")
    body += (
        f'\r\n--{boundary}\r\nContent-Disposition: form-data; name="bundle"; filename="bundle.tar.gz"\r\n'
        "Content-Type: application/gzip\r\n\r\n"
    ).encode() + bundle(variant) + f"\r\n--{boundary}--\r\n".encode()
    response = api.request(
        "POST", API + "/versions", data=body,
        content_type=f"multipart/form-data; boundary={boundary}", private=True,
    )
    for field in ("url", "version_url"):
        share_path(response[field], api.base)
    return select(response, PUBLISH_FIELDS)


def public_state(api, metadata):
    if metadata["archived"]:
        comments = api.request("GET", API + "/comments?status=all", private=True) or []
        return {
            **select(metadata, ("slug", "title", "project", "platform", "archived")),
            "versions": [
                {"n": version["N"], "branch": version["Branch"], "parent": version["Parent"]}
                for version in metadata["versions"] or []
            ],
            "branches": [
                select(branch, ("name", "base", "head")) for branch in metadata["branches"] or []
            ],
            "comments": [select(comment, COMMENT_FIELDS) for comment in comments],
        }
    path = share_path(metadata["url"], api.base)
    history = api.request("GET", path + "/versions")
    comments = api.request("GET", path + "/comments") or []
    return {
        **select(metadata, ("slug", "title", "project", "platform", "url")),
        "versions": [
            select(version, ("n", "branch", "parent", "note", "open_comments"))
            for version in history["versions"] or []
        ],
        "branches": [
            select(branch, ("name", "base", "head")) for branch in history["branches"] or []
        ],
        "comments": [select(comment, COMMENT_FIELDS) for comment in comments],
    }


def run(args, api):
    if args.command == "publish":
        return publish(api, args.branch, args.parent, args.variant)

    try:
        metadata = api.request("GET", API, private=True)
    except APIError as error:
        if args.command == "seed" and error.status == 404:
            return publish(api, "main", None, "seed")
        raise

    if args.command == "conflict":
        if metadata["archived"]:
            raise DemoError("The demo prototype is archived.")
        branch = next((branch for branch in metadata["branches"] if branch["name"] == args.branch), None)
        if branch is None or not branch["head"] or args.parent >= branch["head"]:
            raise DemoError("Supply a stale parent for an existing branch with a published head.")
        try:
            publish(api, args.branch, args.parent, args.variant)
        except APIError as error:
            if error.status == 409:
                return {"status": 409, "error": "Stale parent rejected", "branch": args.branch, "from": args.parent}
            raise
        raise DemoError("Expected HTTP 409, but the service accepted the publication.")

    if args.command == "resolve":
        state = public_state(api, metadata)
        if not any(comment["id"] == args.id for comment in state["comments"]):
            raise DemoError("Comment ID was not found on the demo prototype.")
        if not any(version["n"] == args.version for version in state["versions"]):
            raise DemoError("Reply version was not found on the demo prototype.")
        reply = json.dumps({"reply": f"Исправлено в v{args.version}."}).encode()
        response = api.request(
            "POST", f"/api/comments/{quote(args.id, safe='')}/resolve", data=reply,
            content_type="application/json", private=True,
        )
        return select(response, COMMENT_FIELDS)

    return public_state(api, metadata)


def positive_int(value):
    number = int(value)
    if number < 1:
        raise argparse.ArgumentTypeError("expected a positive integer")
    return number


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="http://127.0.0.1:8137")
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("seed", help="publish the initial main version if the demo is absent")
    commands.add_parser("read", help="show selected metadata, versions, branches and comments")
    for command in ("publish", "conflict"):
        upload = commands.add_parser(command)
        upload.add_argument("--from", dest="parent", type=positive_int, required=True)
        upload.add_argument("--branch", default="review")
        upload.add_argument("--variant", choices=("button", "fix"), default="button")
    resolve = commands.add_parser("resolve")
    resolve.add_argument("--id", required=True)
    resolve.add_argument("--version", type=positive_int, required=True)
    args = parser.parse_args()
    base = args.base.rstrip("/")
    match = re.fullmatch(r"http://127\.0\.0\.1(?::([1-9][0-9]{0,4}))?", base)
    if not match or (match[1] and int(match[1]) > 65535):
        parser.error("--base must be an HTTP origin on 127.0.0.1")
    if hasattr(args, "branch") and not re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,31}", args.branch):
        parser.error("--branch must match the service branch-name format")

    try:
        with open(SECRET, opener=lambda path, flags: os.open(path, flags | os.O_NOFOLLOW)) as source:
            if args.command == "seed":
                fcntl.flock(source, fcntl.LOCK_EX)
            token = json.load(source)["ingest_token"]
            if not isinstance(token, str) or not re.fullmatch(r"[0-9a-f]{64}", token):
                raise ValueError("Invalid local token")
            result = run(args, LocalAPI(base, token))
    except DemoError as error:
        print(error, file=sys.stderr)
        return 1
    except (OSError, ValueError, KeyError, TypeError):
        print("Could not read the local secret, fixture, or expected API fields.", file=sys.stderr)
        return 1

    print(json.dumps(result, ensure_ascii=False, indent=2).replace(token, "[redacted]"))
    return 0


if __name__ == "__main__":
    sys.exit(main())
