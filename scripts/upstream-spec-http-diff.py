#!/usr/bin/env python3
from __future__ import annotations

import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from pathlib import Path


POSTGREST_SOURCE_DIR = Path(
    os.environ.get("POSTGREST_SOURCE_DIR", Path(__file__).resolve().parents[2] / "postgrest")
)
FEATURE_DIR = POSTGREST_SOURCE_DIR / "test/spec/Feature"
ARTIFACT_DIR = Path(os.environ.get("ARTIFACT_DIR", "tmp"))
REPORT_FILENAME = os.environ.get("UPSTREAM_SPEC_HTTP_DIFF_REPORT", "upstream-spec-http-diff-report.json")
COMPAT_PROFILE = os.environ.get("POSTGREST_COMPAT_PROFILE", "v15")
SHARED = f"http://127.0.0.1:{os.environ['SHARED_PORT']}/p/demo/rest/v1"
NATIVE = f"http://127.0.0.1:{os.environ['NATIVE_PORT']}"
FAIL_ON_DIFF = os.environ.get("UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_DIFF", "true").lower() in ("1", "true", "yes")
FAIL_ON_SOURCE_DIFF = os.environ.get("UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_SOURCE_DIFF", "false").lower() in ("1", "true", "yes")
MIN_SOURCE_EXPECTATIONS = int(os.environ.get("UPSTREAM_SPEC_HTTP_DIFF_MIN_SOURCE_EXPECTATIONS", "0"))
INCLUDE_SIDE_EFFECTS = os.environ.get("UPSTREAM_SPEC_HTTP_INCLUDE_SIDE_EFFECTS", "false").lower() in ("1", "true", "yes")
FAIL_ON_SKIPPED = os.environ.get("UPSTREAM_SPEC_HTTP_DIFF_FAIL_ON_SKIPPED", "false").lower() in ("1", "true", "yes")
REQUIRE_SOURCE_EXPECTATIONS_FOR_ALL = os.environ.get(
    "UPSTREAM_SPEC_HTTP_DIFF_REQUIRE_SOURCE_EXPECTATIONS_FOR_ALL",
    "false",
).lower() in ("1", "true", "yes")


@dataclass(frozen=True)
class Case:
    source: str
    line: int
    method: str
    path: str
    headers: tuple[tuple[str, str], ...] = ()
    body: str | bytes | None = None
    origin: str = ""
    offset: int = 0

    @property
    def name(self) -> str:
        safe = re.sub(r"[^A-Za-z0-9_.-]+", "_", self.path.strip("/"))[:96].strip("_")
        return f"{self.source.replace('/', '_').replace('.hs', '')}_{self.line}_{self.method}_{safe or 'root'}"


@dataclass(frozen=True)
class SourceExpectation:
    status: int | None = None
    body_kind: str | None = None
    body: object | None = None
    headers: tuple[tuple[str, str], ...] = ()
    absent_headers: tuple[str, ...] = ()
    no_blank_headers: bool = False
    reason: str = ""


def case_key(case: Case) -> tuple[str, str, str, tuple[tuple[str, str], ...], str | bytes | None]:
    return (case.source, case.method, case.path, case.headers, case.body)


def expectation_key(case: Case) -> tuple:
    key = case_key(case)
    if INCLUDE_SIDE_EFFECTS and side_effect_path(case.path):
        return key + (case.line,)
    return key


def read_source(rel: str) -> str:
    path = FEATURE_DIR / rel
    if not path.exists():
        raise SystemExit(f"missing upstream spec source: {path}")
    return path.read_text()


def line_of(text: str, offset: int) -> int:
    return text.count("\n", 0, offset) + 1


def strip_haskell_comments(text: str) -> str:
    return re.sub(r"--.*", "", text)


def normalize_json_body(raw: str) -> str:
    return raw.strip()


def literal_body(expr: str) -> str | bytes | None:
    expr = expr.strip()
    expr = unwrap_outer_parens(expr)
    if expr in ("mempty", "BL.empty"):
        return ""
    if expr == '""':
        return ""
    m = re.match(r'\[json\|(.*?)\|\]\s*$', expr, re.S)
    if m:
        return normalize_json_body(m.group(1))
    m = re.match(r'\[str\|(.*?)\|\]\s*$', expr, re.S)
    if m:
        return m.group(1)
    m = re.match(r'"((?:[^"\\]|\\.)*)"\s*$', expr, re.S)
    if m:
        return bytes(m.group(1), "utf-8").decode("unicode_escape")
    m = re.match(r'readFixtureFile\s+"([^"]+)"$', expr)
    if m:
        return read_fixture_file(m.group(1))
    return None


def read_fixture_file(name: str) -> bytes:
    path = POSTGREST_SOURCE_DIR / "test/spec/fixtures" / name
    if not path.exists():
        raise SystemExit(f"missing upstream fixture file: {path}")
    return path.read_bytes()


def literal_haskell_string(expr: str) -> str | None:
    expr = expr.strip()
    expr = unwrap_outer_parens(expr)
    if not expr.startswith('"'):
        return None
    return literal_body(expr)


def unwrap_outer_parens(expr: str) -> str:
    expr = expr.strip()
    while expr.startswith("(") and expr.endswith(")"):
        token = balanced_token(expr, 0)
        if token is None or token[1] != len(expr):
            break
        expr = expr[1:-1].strip()
    return expr


def literal_headers(expr: str, bindings: dict[str, tuple[tuple[str, str], ...]] | None = None) -> tuple[tuple[str, str], ...] | None:
    bindings = bindings or {}
    expr = " ".join(expr.strip().split())
    expr = unwrap_outer_parens(expr)
    if expr in ("mempty", "[]"):
        return ()
    m = re.match(r'acceptHdrs\s+"([^"]+)"$', expr)
    if m:
        return (("Accept", m.group(1)),)
    m = re.match(r"rangeHdrs\s+\(ByteRangeFromTo\s+(\d+)\s+(\d+)\)$", expr)
    if m:
        return (("Range-Unit", "items"), ("Range", f"{m.group(1)}-{m.group(2)}"))
    m = re.match(r"rangeHdrsWithCount\s+\(ByteRangeFromTo\s+(\d+)\s+(\d+)\)$", expr)
    if m:
        return (("Range-Unit", "items"), ("Range", f"{m.group(1)}-{m.group(2)}"), ("Prefer", "count=exact"))
    m = re.match(r'authHeaderJWT\s+"([^"]+)"$', expr)
    if m:
        return (("Authorization", f"Bearer {m.group(1)}"),)
    if expr.startswith("[") and expr.endswith("]"):
        pairs = re.findall(r'\(\s*"([^"]+)"\s*,\s*"([^"]*)"\s*\)', expr)
        if pairs:
            return tuple((k, v) for k, v in pairs)
        helpers = re.findall(r'authHeaderJWT\s+"([^"]+)"', expr)
        names = [part.strip() for part in expr[1:-1].split(",") if part.strip()]
        if helpers and len(helpers) == len(names):
            return tuple(("Authorization", f"Bearer {token}") for token in helpers)
        resolved: list[tuple[str, str]] = []
        for name in names:
            value = bindings.get(name)
            if value is None:
                resolved = []
                break
            resolved.extend(value)
        if resolved:
            return tuple(resolved)
        if expr == "[]":
            return ()
    return None


def balanced_token(text: str, start: int) -> tuple[str, int] | None:
    i = start
    while i < len(text) and text[i].isspace():
        i += 1
    if i >= len(text):
        return None
    if text.startswith("[json|", i):
        end = text.find("|]", i + 6)
        if end < 0:
            return None
        return text[i : end + 2], end + 2
    if text.startswith("[str|", i):
        end = text.find("|]", i + 5)
        if end < 0:
            return None
        return text[i : end + 2], end + 2
    if text[i] == '"':
        j = i + 1
        escaped = False
        while j < len(text):
            ch = text[j]
            if escaped:
                escaped = False
            elif ch == "\\":
                escaped = True
            elif ch == '"':
                return text[i : j + 1], j + 1
            j += 1
        return None
    if text[i] == "[":
        depth = 0
        j = i
        while j < len(text):
            if text[j] == "[":
                depth += 1
            elif text[j] == "]":
                depth -= 1
                if depth == 0:
                    return text[i : j + 1], j + 1
            j += 1
        return None
    if text[i] == "(":
        depth = 0
        j = i
        while j < len(text):
            if text[j] == "(":
                depth += 1
            elif text[j] == ")":
                depth -= 1
                if depth == 0:
                    return text[i : j + 1], j + 1
            j += 1
        return None
    m = re.match(r"[A-Za-z0-9_.$]+", text[i:])
    if not m:
        return None
    return m.group(0), i + len(m.group(0))


def literal_body_with_bindings(expr: str, bindings: dict[str, str | bytes]) -> str | bytes | None:
    expr = unwrap_outer_parens(expr.strip())
    if expr in bindings:
        return bindings[expr]
    return literal_body(expr)


def extract_header_bindings(text: str) -> dict[str, tuple[tuple[str, str], ...]]:
    bindings: dict[str, tuple[tuple[str, str], ...]] = {}
    for m in re.finditer(r'\blet\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(authHeaderJWT\s+"[^"]+")', text):
        value = literal_headers(m.group(2))
        if value is not None:
            bindings[m.group(1)] = value
    return bindings


def extract_body_bindings(text: str) -> dict[str, str | bytes]:
    bindings: dict[str, str | bytes] = {}
    for m in re.finditer(r'\blet\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(readFixtureFile\s+"[^"]+")', text):
        value = literal_body(m.group(2))
        if value is not None:
            bindings[m.group(1)] = value
    return bindings


def extract_post_cases(source: str, text: str, body_bindings: dict[str, str | bytes]) -> tuple[list[Case], list[tuple[int, str]]]:
    cases: list[Case] = []
    skipped: list[tuple[int, str]] = []
    for m in re.finditer(r'(?m)^\s*(?:[A-Za-z_][A-Za-z0-9_]*\s+<-\s+)?post\s+', text):
        call_offset = m.start() + m.group(0).rfind("post")
        line = line_of(text, call_offset)
        path_token = balanced_token(text, m.end())
        if path_token is None:
            skipped.append((line, "post path is not parseable"))
            continue
        path_expr, pos = path_token
        path = literal_haskell_string(path_expr)
        if path is None:
            skipped.append((line, f"post path is not a supported literal: {path_expr[:48]}"))
            continue
        token = balanced_token(text, pos)
        if token is None:
            skipped.append((line, "post body is not a supported literal"))
            continue
        body_expr, _ = token
        body = literal_body_with_bindings(body_expr, body_bindings)
        if body is None:
            skipped.append((line, f"post body is not a supported literal: {body_expr[:48]}"))
            continue
        headers: tuple[tuple[str, str], ...] = ()
        if body_expr.strip().startswith("[json|") or (isinstance(body, str) and strings_nonempty_json_default(body)):
            headers = (("Content-Type", "application/json"),)
        cases.append(Case(source, line, "POST", path, headers, body, "post", call_offset))
    return cases, skipped


def extract_get_cases(source: str, text: str) -> tuple[list[Case], list[tuple[int, str]]]:
    out: list[Case] = []
    skipped: list[tuple[int, str]] = []
    for m in re.finditer(r'(?m)^\s*(?:[A-Za-z_][A-Za-z0-9_]*\s+<-\s+)?get\s+', text):
        call_offset = m.start() + m.group(0).rfind("get")
        line = line_of(text, call_offset)
        token = balanced_token(text, m.end())
        if token is None:
            skipped.append((line, "get path is not parseable"))
            continue
        path_expr, _ = token
        path = literal_haskell_string(path_expr)
        if path is None:
            skipped.append((line, f"get path is not a supported literal: {path_expr[:48]}"))
            continue
        out.append(Case(source, line, "GET", path, origin="get", offset=call_offset))
    return out, skipped


def extract_request_cases(
    source: str,
    text: str,
    header_bindings: dict[str, tuple[tuple[str, str], ...]],
    body_bindings: dict[str, str | bytes],
) -> tuple[list[Case], list[tuple[int, str]]]:
    cases: list[Case] = []
    skipped: list[tuple[int, str]] = []
    for m in re.finditer(r'\brequest\s+method(Get|Post|Head|Patch|Delete|Options)\s+', text):
        line = line_of(text, m.start())
        method = m.group(1).upper()
        pos = m.end()
        path_token = balanced_token(text, pos)
        if path_token is None:
            skipped.append((line, "request path is not parseable"))
            continue
        path_expr, pos = path_token
        path = literal_haskell_string(path_expr)
        if path is None:
            skipped.append((line, f"request path is not a supported literal: {path_expr[:64]}"))
            continue
        header_token = balanced_token(text, pos)
        if header_token is None:
            skipped.append((line, "request headers are not parseable"))
            continue
        header_expr, pos = header_token
        headers = literal_headers(header_expr, header_bindings)
        if headers is None:
            skipped.append((line, f"unsupported request headers: {header_expr[:64]}"))
            continue
        body_token = balanced_token(text, pos)
        if body_token is None:
            skipped.append((line, "request body is not parseable"))
            continue
        body_expr, _ = body_token
        body = literal_body_with_bindings(body_expr, body_bindings)
        if body is None:
            skipped.append((line, f"unsupported request body: {body_expr[:64]}"))
            continue
        if (body_expr.strip().startswith("[json|") or (isinstance(body, str) and strings_nonempty_json_default(body))) and not any(k.lower() == "content-type" for k, _ in headers):
            headers = tuple(headers) + (("Content-Type", "application/json"),)
        cases.append(Case(source, line, method, path, tuple(headers), body, "request", m.start()))
    return cases, skipped


def strings_nonempty_json_default(body: str) -> bool:
    return strings_trimmed_nonempty(body)


def strings_trimmed_nonempty(body: str) -> bool:
    return body.strip() != ""


def side_effect_path(path: str) -> bool:
    return any(token in path for token in ("/rpc/reset_sequence", "/rpc/callcounter"))


def response_status(expr: str) -> int | None:
    expr = expr.strip()
    if expr.isdigit():
        return int(expr)
    aliases = {
        "badRequest400": 400,
        "internalServerError500": 500,
        "notFound404": 404,
        "forbidden403": 403,
        "unauthorized401": 401,
        "notAcceptable406": 406,
    }
    if expr in aliases:
        return aliases[expr]
    m = re.match(r"HTTP\.status(\d+)$", expr)
    if m:
        return int(m.group(1))
    m = re.search(r"Status\s*\{\s*statusCode\s*=\s*(\d+)", expr)
    if m:
        return int(m.group(1))
    return None


def response_body_expectation(expr: str) -> SourceExpectation | None:
    expr = unwrap_outer_parens(expr.strip())
    m = re.match(r"if\s+actualPgVersion\s+<\s+pgVersion180\s+then\s+(\[json\|.*?\|\])\s+else\s+(\[json\|.*\|\])$", expr, re.S)
    if m:
        return response_body_expectation(m.group(1))
    status = response_status(expr)
    if status is not None:
        return SourceExpectation(status=status, reason="status-only")
    if expr.startswith("[json|"):
        raw = literal_body(expr)
        if raw is None:
            return None
        try:
            return SourceExpectation(body_kind="json", body=json.loads(raw), reason="json")
        except Exception as exc:
            return SourceExpectation(reason=f"json expectation is not parseable: {exc}")
    raw = literal_body(expr)
    if raw is not None:
        return SourceExpectation(body_kind="raw", body=raw, reason="raw")
    return None


def with_expectation_metadata(expected: SourceExpectation, block: str) -> SourceExpectation:
    headers: list[tuple[str, str]] = []
    absent_headers: list[str] = []
    no_blank_headers = expected.no_blank_headers
    for name, value in re.findall(r'matchHeader\s+"([^"]+)"\s+"([^"]*)"', block):
        headers.append((name.lower(), value))
    for name, value in re.findall(r'elem\s+\(\s*"([^"]+)"\s*,\s*"([^"]*)"\s*\)', block):
        headers.append((name.lower(), value))
    if "noProfileHeader" in block:
        absent_headers.append("content-profile")
    if "noBlankHeader" in block:
        no_blank_headers = True
    return SourceExpectation(
        status=expected.status,
        body_kind=expected.body_kind,
        body=expected.body,
        headers=tuple(headers),
        absent_headers=tuple(absent_headers),
        no_blank_headers=no_blank_headers,
        reason=expected.reason,
    )


def manual_source_expectation(block: str, case: Case) -> SourceExpectation | None:
    status: int | None = None
    for pattern in (
        r"simpleStatus\s+\w+\s+`shouldBe`\s+([A-Za-z0-9_.{} =\"]+)",
        r"\w*Status\s+`shouldBe`\s+(Status\s*\{[^}]+\})",
    ):
        m = re.search(pattern, block)
        if m:
            status = response_status(m.group(1))
            if status is not None:
                break
    body_expected: SourceExpectation | None = None
    m = re.search(r"(?:simpleBody\s+\w+|\w*Body|respBody)\s+`shouldBe`\s+", block)
    if m:
        token = balanced_token(block, m.end())
        if token is not None:
            body_expr, _ = token
            if body_expr == "file" and isinstance(case.body, bytes):
                body_expected = SourceExpectation(body_kind="raw-bytes", body=case.body, reason="raw-bytes")
            else:
                body_expected = response_body_expectation(body_expr)
    expected = body_expected or SourceExpectation(reason="manual")
    if status is not None:
        expected = SourceExpectation(
            status=status,
            body_kind=expected.body_kind,
            body=expected.body,
            reason=expected.reason,
        )
    expected = with_expectation_metadata(expected, block)
    if expected.status is None and expected.body_kind is None and not expected.headers and not expected.absent_headers and not expected.no_blank_headers:
        return None
    return expected


def source_expectation_for_case(text: str, case: Case) -> SourceExpectation | None:
    next_call = re.search(r'\b(?:get|post|request)\s+(?:"|method[A-Z])', text[case.offset + 1 :])
    boundary = len(text) if next_call is None else case.offset + 1 + next_call.start()
    block = text[case.offset:boundary]
    should = text.find("shouldRespondWith", case.offset, boundary)
    if should < 0:
        return manual_source_expectation(block, case)
    pos = should + len("shouldRespondWith")
    while pos < len(text) and (text[pos].isspace() or text[pos] == "`"):
        pos += 1
    token = balanced_token(text, pos)
    if token is None:
        return None
    body_expr, pos = token
    expected = response_body_expectation(body_expr)
    if expected is None:
        return None
    status = expected.status
    window = text[pos:min(boundary, pos + 800)]
    m = re.search(r"matchStatus\s*=\s*(?:HTTP\.status)?(\d+)", window)
    if m:
        status = int(m.group(1))
    elif status is None:
        status = 200
    return with_expectation_metadata(
        SourceExpectation(status=status, body_kind=expected.body_kind, body=expected.body, reason=expected.reason),
        block,
    )


def extract_cases() -> tuple[list[Case], list[tuple[str, int, str]]]:
    cases: list[Case] = []
    skipped: list[tuple[str, int, str]] = []
    for rel in ("Query/QuerySpec.hs", "Query/RpcSpec.hs"):
        text = strip_haskell_comments(read_source(rel))
        header_bindings = extract_header_bindings(text)
        body_bindings = extract_body_bindings(text)
        get_cases, get_skipped = extract_get_cases(rel, text)
        cases.extend(get_cases)
        post_cases, post_skipped = extract_post_cases(rel, text, body_bindings)
        cases.extend(post_cases)
        req_cases, req_skipped = extract_request_cases(rel, text, header_bindings, body_bindings)
        cases.extend(req_cases)
        skipped.extend((rel, line, reason) for line, reason in get_skipped + post_skipped + req_skipped)
    unique: dict[tuple, Case] = {}
    for case in cases:
        if side_effect_path(case.path) and not INCLUDE_SIDE_EFFECTS:
            skipped.append((case.source, case.line, f"side-effectful same-DB diff skipped: {case.path}"))
            continue
        key = expectation_key(case)
        unique.setdefault(key, case)
    return sorted(unique.values(), key=lambda c: (c.source, c.line, c.method, c.path)), skipped


def extract_source_expectations(cases: list[Case]) -> dict[tuple, SourceExpectation]:
    texts = {
        rel: strip_haskell_comments(read_source(rel))
        for rel in sorted({case.source for case in cases})
    }
    expectations: dict[tuple, SourceExpectation] = {}
    for case in cases:
        expected = source_expectation_for_case(texts[case.source], case)
        if expected is not None:
            expectations[expectation_key(case)] = expected
    return expectations


def request(base: str, case: Case) -> dict:
    if case.body is None:
        data = None
    elif isinstance(case.body, bytes):
        data = case.body
    else:
        data = case.body.encode()
    req = urllib.request.Request(base + encode_path(case.path), data=data, headers=dict(case.headers), method=case.method)
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            status = resp.status
            headers = {k.lower(): v for k, v in resp.headers.items()}
            raw = resp.read()
    except urllib.error.HTTPError as exc:
        status = exc.code
        headers = {k.lower(): v for k, v in exc.headers.items()}
        raw = exc.read()
    except Exception as exc:
        status = -1
        headers = {}
        raw = json.dumps({"error": type(exc).__name__, "message": str(exc)}).encode()
    try:
        parsed = json.loads(raw.decode()) if raw else None
    except Exception:
        parsed = raw.decode(errors="replace")
    return {"status": status, "headers": headers, "raw": raw, "parsed": parsed}


def comparable_headers(resp: dict) -> dict:
    keep = {}
    for name in ("content-range", "range-unit", "preference-applied", "content-type", "location"):
        value = resp["headers"].get(name)
        if value:
            keep[name] = value
    return keep


def encode_path(path: str) -> str:
    if not path.startswith("/"):
        path = "/" + path
    return urllib.parse.quote(path, safe="/:?&=,().!*'@$;+-_~%")


def equivalent(shared: dict, native: dict, case: Case) -> bool:
    if shared["status"] != native["status"]:
        return False
    if comparable_headers(shared) != comparable_headers(native):
        return False
    if case.method == "HEAD":
        return True
    if isinstance(shared["parsed"], (dict, list, int, float, bool)) or shared["parsed"] is None:
        return shared["parsed"] == native["parsed"]
    return shared["raw"] == native["raw"]


def source_equivalent(shared: dict, expected: SourceExpectation, case: Case) -> bool:
    if expected.status is not None and shared["status"] != expected.status:
        return False
    for name, value in expected.headers:
        if shared["headers"].get(name.lower()) != value:
            return False
    for name in expected.absent_headers:
        if shared["headers"].get(name.lower()) not in ("", None):
            return False
    if expected.no_blank_headers and any(name.strip() == "" for name in shared["headers"]):
        return False
    if case.method != "HEAD" and expected.body_kind is not None:
        if expected.body_kind == "json":
            return shared["parsed"] == expected.body
        if expected.body_kind == "raw":
            return shared["raw"].decode(errors="replace") == expected.body
        if expected.body_kind == "raw-bytes":
            return shared["raw"] == expected.body
        return False
    return True


def source_expectation_summary(expected: SourceExpectation | None, ok: bool | None) -> dict | None:
    if expected is None:
        return None
    return {
        "status": expected.status,
        "body_kind": expected.body_kind,
        "body": summarize(expected.body) if expected.body_kind is not None else None,
        "headers": dict(expected.headers),
        "absent_headers": list(expected.absent_headers),
        "no_blank_headers": expected.no_blank_headers,
        "reason": expected.reason,
        "ok": ok,
    }


def report_body(value: str | bytes | None) -> str | dict | None:
    if isinstance(value, bytes):
        return {"bytes": len(value), "hex_prefix": value[:24].hex()}
    return value


def summarize(value, limit=900):
    if isinstance(value, bytes):
        return report_body(value)
    rendered = json.dumps(value, ensure_ascii=False, sort_keys=True)
    if len(rendered) <= limit:
        return value
    return rendered[:limit] + f"... <truncated {len(rendered) - limit} chars>"


def main() -> int:
    ARTIFACT_DIR.mkdir(parents=True, exist_ok=True)
    cases, skipped = extract_cases()
    expectations = extract_source_expectations(cases)
    failed: list[tuple[Case, dict, dict, SourceExpectation | None, bool | None, bool]] = []
    source_expected_total = 0
    source_expected_passed = 0
    source_expected_failed = 0
    native_failed_source_passed = 0
    source_only_total = 0
    source_failures: list[tuple[Case, dict, SourceExpectation]] = []
    missing_source_expectations: list[Case] = []
    for index, case in enumerate(cases, 1):
        shared = request(SHARED, case)
        source_only = INCLUDE_SIDE_EFFECTS and side_effect_path(case.path)
        native = shared if source_only else request(NATIVE, case)
        expected = expectations.get(expectation_key(case))
        source_ok = None
        if expected is not None:
            source_expected_total += 1
            source_ok = source_equivalent(shared, expected, case)
            if source_ok:
                source_expected_passed += 1
            else:
                source_expected_failed += 1
                source_failures.append((case, shared, expected))
        else:
            missing_source_expectations.append(case)
        ok = bool(source_ok) if source_only and expected is not None else equivalent(shared, native, case)
        if source_only:
            source_only_total += 1
        if not ok and source_ok:
            native_failed_source_passed += 1
        mode = "SOURCE" if source_only else "DIFF"
        print(f"upstream_spec_http_diff {index:03d}/{len(cases):03d} {case.name}: {'PASS' if ok else 'FAIL'} {mode}")
        if not ok:
            failed.append((case, shared, native, expected, source_ok, source_only))
            (ARTIFACT_DIR / f"upstream-spec-{case.name}.shared.raw").write_bytes(shared["raw"])
            (ARTIFACT_DIR / f"upstream-spec-{case.name}.native.raw").write_bytes(native["raw"])
            print(json.dumps({
                "case": {
                    "source": case.source,
                    "line": case.line,
                    "method": case.method,
                    "path": case.path,
                    "headers": dict(case.headers),
                    "body": report_body(case.body),
                },
                "shared": {"status": shared["status"], "headers": comparable_headers(shared), "body": summarize(shared["parsed"])},
                "native": {"status": native["status"], "headers": comparable_headers(native), "body": summarize(native["parsed"])},
                "source_expected": source_expectation_summary(expected, source_ok),
            }, ensure_ascii=False, sort_keys=True, indent=2))
    report = {
        "compat_profile": COMPAT_PROFILE,
        "native_target": "postgrest/postgrest:v12.2.3",
        "source_expectations_target": "PostgREST v15 pre-release source checkout",
        "total_extracted": len(cases),
        "passed": len(cases) - len(failed),
        "failed": len(failed),
        "skipped": len(skipped),
        "source_expected_total": source_expected_total,
        "source_expected_passed": source_expected_passed,
        "source_expected_failed": source_expected_failed,
        "missing_source_expectations": len(missing_source_expectations),
        "native_failed_source_passed": native_failed_source_passed,
        "source_only": source_only_total,
        "native_compared": len(cases) - source_only_total,
        "skipped_reasons": [{"source": src, "line": line, "reason": reason} for src, line, reason in skipped[:200]],
        "missing_source_expectation_cases": [
            {
                "source": case.source,
                "line": case.line,
                "method": case.method,
                "path": case.path,
                "name": case.name,
                "headers": dict(case.headers),
                "body": report_body(case.body),
            }
            for case in missing_source_expectations[:200]
        ],
        "source_expectation_failures": [
            {
                "source": case.source,
                "line": case.line,
                "method": case.method,
                "path": case.path,
                "name": case.name,
                "headers": dict(case.headers),
                "body": report_body(case.body),
                "shared": {"status": shared["status"], "headers": comparable_headers(shared), "body": summarize(shared["parsed"])},
                "source_expected": source_expectation_summary(expected, False),
            }
            for case, shared, expected in source_failures
        ],
        "failures": [
            {
                "source": case.source,
                "line": case.line,
                "method": case.method,
                "path": case.path,
                "name": case.name,
                "headers": dict(case.headers),
                "body": report_body(case.body),
                "shared": {"status": shared["status"], "headers": comparable_headers(shared), "body": summarize(shared["parsed"])},
                "native": {"status": native["status"], "headers": comparable_headers(native), "body": summarize(native["parsed"])},
                "source_expected": source_expectation_summary(expected, source_ok),
                "source_only": source_only,
            }
            for case, shared, native, expected, source_ok, source_only in failed
        ],
    }
    (ARTIFACT_DIR / REPORT_FILENAME).write_text(json.dumps(report, indent=2, sort_keys=True) + "\n")
    print(
        "upstream spec HTTP diff summary: "
        f"extracted={report['total_extracted']} passed={report['passed']} failed={report['failed']} skipped={report['skipped']}"
    )
    print(
        "upstream source expectation summary: "
        f"parsed={source_expected_total} passed={source_expected_passed} failed={source_expected_failed} "
        f"missing={len(missing_source_expectations)} "
        f"native_diff_but_source_passed={native_failed_source_passed} source_only={source_only_total}"
    )
    if skipped and FAIL_ON_SKIPPED:
        print(
            "skipped upstream HTTP extraction cases: "
            + ", ".join(f"{src}:{line} {reason}" for src, line, reason in skipped[:20]),
            file=sys.stderr,
        )
        return 1
    if REQUIRE_SOURCE_EXPECTATIONS_FOR_ALL and missing_source_expectations:
        print(
            "missing upstream source expectations: "
            + ", ".join(case.name for case in missing_source_expectations[:20]),
            file=sys.stderr,
        )
        return 1
    if source_expected_total < MIN_SOURCE_EXPECTATIONS:
        print(
            f"parsed upstream source expectations below minimum: parsed={source_expected_total} "
            f"minimum={MIN_SOURCE_EXPECTATIONS}",
            file=sys.stderr,
        )
        return 1
    if source_expected_failed and FAIL_ON_SOURCE_DIFF:
        print(
            "failed upstream source expectation cases: "
            + ", ".join(case.name for case, _, _ in source_failures[:20]),
            file=sys.stderr,
        )
        return 1
    if failed and FAIL_ON_DIFF:
        print("failed upstream spec HTTP diff cases: " + ", ".join(case.name for case, _, _, _, _, _ in failed[:20]), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
