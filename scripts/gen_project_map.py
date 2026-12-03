#!/usr/bin/env python3
"""Generate a source-derived project map; stdlib only, no auxiliary writes."""
import argparse
import difflib
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
OUTPUT = ROOT / "PROJECT_MAP.md"
MODULES = "web/src/components/modules"
ENDPOINTS = "web/src/api/endpoints"
HANDLERS = "internal/server/handlers"
TOKEN = re.compile(r'"(?:\\.|[^"\\])*"|\'(?:\\.|[^\'\\])*\'|`[^`]*`|//[^\n]*|/\*.*?\*/', re.S)
IMPORT = re.compile(r'''(?:\bfrom\s*|\bimport\s*\()(["'])([^"']+)\1''')


def read(path):
    return (ROOT / path).read_text(encoding="utf-8")


def files(relative, suffixes):
    """Walk only named source roots, sorting repository-relative slash paths."""
    start = ROOT / relative
    if not start.is_dir():
        raise ValueError(f"missing source root: {relative}")
    result = []
    for path in start.rglob("*"):
        if path.is_symlink():
            raise ValueError(f"unsupported symlink: {path.relative_to(ROOT).as_posix()}")
        if path.is_file() and path.suffix in suffixes:
            result.append(path.relative_to(ROOT).as_posix())
    return sorted(result)


def production(path):
    return not (path.endswith(("_test.go", ".test.ts", ".test.tsx", ".spec.ts", ".spec.tsx"))
                or "__tests__" in Path(path).parts)


def source(path, line=None, label=None):
    return f"[{label or path}]({path}{'#L' + str(line) if line else ''})"


def comments(text):
    return TOKEN.sub(lambda m: re.sub(r"[^\n]", " ", m[0])
                     if m[0].startswith(("//", "/*")) else m[0], text)


def enclosed(text, start, opening="(", closing=")"):
    """Return balanced contents/end, skipping quoted literals and comments."""
    if text[start] != opening:
        raise ValueError("expected opening delimiter")
    depth, pos = 1, start + 1
    while pos < len(text):
        token = TOKEN.match(text, pos)
        if token:
            pos = token.end()
            continue
        if text[pos] == opening:
            depth += 1
        elif text[pos] == closing:
            depth -= 1
            if not depth:
                return text[start + 1:pos], pos + 1
        pos += 1
    raise ValueError("unbalanced source declaration")


def chain(text, start, name):
    match = re.match(re.escape(name) + r"\s*\(", text[start:])
    if not match:
        raise ValueError(f"unsupported {name} declaration")
    args, end = enclosed(text, start + match.end() - 1)
    calls = [(name, args)]
    while True:
        match = re.match(r"\s*\.\s*(\w+)\s*\(", text[end:])
        if not match:
            return calls, end
        args, end = enclosed(text, end + match.end() - 1)
        calls.append((match[1], args))


def go_routes():
    groups, helpers = [], []
    for path in files(HANDLERS, {".go"}):
        if not production(path):
            continue
        text = comments(read(path))
        consumed_groups = consumed_routes = 0
        for fn in re.finditer(r"func (register\w+Routes)\(\)\s*\{", text):
            helpers.append(fn[1])
            body, _ = enclosed(text, fn.end() - 1, "{", "}")
            for match in re.finditer(r"router\.NewGroupRouter\s*\(", body):
                calls, _ = chain(body, match.start(), "router.NewGroupRouter")
                if not re.fullmatch(r'"[^"\\]*"', calls[0][1].strip()):
                    raise ValueError(f"nonliteral group in {path}")
                prefix = calls[0][1].strip()[1:-1]
                middlewares, routes = [], []
                for name, args in calls[1:]:
                    if name == "Use":
                        middlewares.extend(re.findall(r"middleware\.(\w+)\(", args))
                    elif name == "AddRoute":
                        start = args.find("router.NewRoute")
                        rcalls, end = chain(args, start, "router.NewRoute")
                        if args[:start].strip() or args[end:].strip() not in {"", ","}:
                            raise ValueError(f"unsupported route expression in {path}")
                        route = re.fullmatch(r'\s*"([^"\\]*)"\s*,\s*http\.Method(\w+)\s*', rcalls[0][1])
                        if not route or any(n not in {"Use", "Handle"} for n, _ in rcalls[1:]):
                            raise ValueError(f"unsupported route in {path}")
                        routes.append((route[2].upper(), route[1]))
                    else:
                        raise ValueError(f"unsupported group call {name} in {path}")
                absolute = fn.end() + match.start()
                line = text.count("\n", 0, absolute) + 1
                groups.append((path, line, prefix, middlewares, sorted(routes)))
                consumed_groups += 1
                consumed_routes += len(routes)
        if consumed_groups != len(re.findall(r"router\.NewGroupRouter\s*\(", text)):
            raise ValueError(f"unconsumed group declarations in {path}")
        if consumed_routes != len(re.findall(r"router\.NewRoute\s*\(", text)):
            raise ValueError(f"unconsumed route declarations in {path}")
    coordinator = comments(read(f"{HANDLERS}/routes.go"))
    actual = re.findall(r"\b(register\w+Routes)\(\)", coordinator)
    if sorted(helpers) != sorted(actual):
        raise ValueError("route helper/coordinator coverage mismatch")
    return sorted(groups)


def buckets(paths, root):
    result = {}
    for path in paths:
        part = path[len(root) + 1:].split("/")[0]
        key = Path(part).stem if "." in part else part
        result.setdefault(key, []).append(path)
    return dict(sorted(result.items()))


def resolve_import(owner, target, known):
    if target.startswith("@/"):
        base = ROOT / "web/src" / target[2:]
    elif target.startswith("."):
        base = ROOT / owner
        base = base.parent / target
    else:
        return None
    relative = base.resolve().relative_to(ROOT).as_posix()
    for candidate in (relative, relative + ".ts", relative + ".tsx",
                      relative + "/index.ts", relative + "/index.tsx"):
        if candidate in known:
            return candidate
    return None


def imports(path, known):
    return sorted({resolved for _, target in IMPORT.findall(comments(read(path)))
                   if (resolved := resolve_import(path, target, known))})


def endpoint_data(paths):
    result = {}
    for key, members in buckets(paths, ENDPOINTS).items():
        urls = set()
        for path in members:
            for token in TOKEN.finditer(comments(read(path))):
                value = token[0]
                if value[0] not in "\"'`" or not value[1:].startswith(("/api/", "/v1")):
                    continue
                url = re.sub(r"\$\{[^}]*\}", "{expr}", value[1:-1]).split("?")[0]
                urls.add(url)
        result[key] = (members, sorted(urls))
    return result


def nav_data():
    path = "web/src/route/config.tsx"
    text = comments(read(path))
    components = dict(re.findall(r"const (\w+) = lazyWithPreload\(\(\) => import\('(@/components/modules/[^']+)'\)", text))
    routes = re.findall(r"\{ id: '([^']+)', label: '[^']+', icon: \w+, component: (\w+) \}", text)
    declared = re.search(r"export const ROUTES: RouteConfig\[\] = \[(.*?)\];", text, re.S)
    if not declared or len(routes) != declared[1].count("{ id:"):
        raise ValueError("unsupported navigation registry")
    roles = {}
    for role in ("ADMIN", "USER"):
        match = re.search(rf"export const {role}_ROUTE_IDS = \[(.*?)\] as const", text, re.S)
        if not match:
            raise ValueError(f"missing {role} route IDs")
        roles[role] = re.findall(r"'([^']+)'", match[1])
    groups = re.findall(r"\{ labelKey: '([^']+)', routeIds: \[([^]]+)\] \}", text)
    group_for = {item: key for key, ids in groups for item in re.findall(r"'([^']+)'", ids)}
    if set(group_for) != set(roles["ADMIN"]):
        raise ValueError("admin navigation group coverage mismatch")
    return [(rid, components[component].replace("@/", "web/src/"),
             "/".join(role.lower() for role, ids in roles.items() if rid in ids),
             group_for.get(rid, "-")) for rid, component in routes], roles, groups


def wrap_items(items, width=118):
    rows = []
    for item in items:
        if rows and len(rows[-1]) + len(item) + 2 <= width:
            rows[-1] += "; " + item
        else:
            rows.append(item)
    return rows or ["(none)"]


def generate():
    groups = go_routes()
    ui_files = [p for p in files(MODULES, {".ts", ".tsx"}) if production(p)]
    api_files = [p for p in files(ENDPOINTS, {".ts", ".tsx"}) if production(p)]
    ui, endpoints = buckets(ui_files, MODULES), endpoint_data(api_files)
    nav, roles, nav_groups = nav_data()
    lines = ["# Project map / 项目地图", "", "<!-- Generated by scripts/gen_project_map.py; do not edit by hand. -->", "",
             "## Reading / 阅读方式", "",
             "- Source-derived structural index, not a runtime call graph or permission audit.",
             "- Paths and inventories are sorted; role/group sequences below preserve configured UI order.",
             "- UI → API means direct imports anywhere inside that module subtree (including type imports).",
             "  Shared UI imports are not followed. API buckets include the facade/subtree, not cross-bucket dependencies.",
             "- API examples are quoted /api/ or /v1 strings/templates, not proven HTTP calls; `{expr}` is opaque.",
             "  Examples do not imply a one-to-one UI/API/backend relationship; HTTP declarations below are authoritative.",
             "- Go extraction supports literal NewGroupRouter/NewRoute fluent chains in register*Routes helpers.",
             "  It checks consumed declaration counts/coordinator coverage, but is not a Go/TS compiler or auth evaluator.",
             "  HTTP summaries show group middleware only; inspect source for route-level middleware/handlers.", "",
             "## Navigation / 左侧栏与手机底栏", "",
             f"Sources: {source('web/src/components/modules/navbar/navbar.tsx')}, {source('web/src/route/config.tsx')}.",
             "Administrator sections are grouped; other roles use the flat user sequence. Unknown roles use user routes."]
    for role, ids in roles.items():
        lines.append(f"- {role.lower()}: " + " → ".join(ids))
    for key, ids in nav_groups:
        lines.append(f"- {key}: " + " → ".join(re.findall(r"'([^']+)'", ids)))
    lines += ["", "| ID | Component import | Roles | Admin group |", "|---|---|---|---|"]
    for rid, component, role, group in sorted(nav):
        lines.append(f"| {rid} | `{component}` | {role} | {group} |")
    lines += ["", "## UI modules → endpoint imports", "",
              f"Root: `{MODULES}/`; production TS/TSX only; counts include nested files.",
              "Endpoint names below are relative to `web/src/api/endpoints/` (extension omitted).", ""]
    known = set(api_files)
    for key, members in ui.items():
        refs = sorted({p[len(ENDPOINTS) + 1:].rsplit('.', 1)[0]
                       for member in members for p in imports(member, known)})
        entry = next((p for p in members if p == f"{MODULES}/{key}/index.tsx"), members[0])
        lines.append(f"- {source(entry, label=key)} ({len(members)} files): " +
                     (", ".join(f"`{p}`" for p in refs) or "no direct endpoint imports"))
    lines += ["", "## Endpoint buckets / 前端 API", "",
              "Each bucket combines a top-level facade and its same-name directory; examples are lexically first two.", ""]
    declared_paths = {}
    for path, _, prefix, _, routes in groups:
        for _, suffix in routes:
            declared_paths.setdefault(prefix.rstrip("/") + suffix, set()).add(Path(path).stem)
    lines.append("Static URL → handler names match literal full paths only; HTTP methods are not inferred.")
    lines.append("Dynamic expressions, composed base URLs, and permission checks require source inspection.")
    lines.append("")
    for key, (members, urls) in endpoints.items():
        entry = f"{ENDPOINTS}/{key}.ts"
        if entry not in members:
            entry = members[0]
        lines.append(f"- {source(entry, label=key)}: {len(members)} files, {len(urls)} URL patterns" +
                     ("; " + ", ".join(f"`{url}`" for url in urls[:2]) if urls else "; no URL literals found"))
        matches = sorted({adapter for url in urls for adapter in declared_paths.get(url, set())})
        if urls:
            lines.append("  Static path matches: " + (", ".join(matches) or "none (inspect dynamic/base URL composition)"))
    lines += ["", "## HTTP declarations / 显式 HTTP 组", "",
              f"Assembly: {source(HANDLERS + '/routes.go')} → {source('internal/server/router/router.go')};",
              f"caller: {source('internal/server/server.go', 60)} (RegisterRoutes before RegisterAll).",
              f"{len(groups)} groups / {sum(len(g[4]) for g in groups)} route declarations; paths below are group-relative.",
              "Group middleware order is preserved. `public` means no group middleware, not an authorization conclusion.", ""]
    for path, line, prefix, middleware, routes in groups:
        lines.append(f"- {source(path, line, Path(path).stem)} `{prefix or '(root)'}` [{', '.join(middleware) or 'public'}]")
        lines.extend("  " + row for row in wrap_items([f"`{method} {suffix or '/ (empty suffix)'}`" for method, suffix in routes]))
    server_path = "internal/server/server.go"
    server_text = comments(read(server_path))
    extras = re.findall(r'r\.Any\("([^"\\]*)", (\w+)\)', server_text)
    lines.append("- Direct Gin routes outside the coordinator (Any is Gin-defined, not a custom method list):")
    for url, handler in sorted(extras):
        lines.append(f"  `{url}` → `{handler}` in {source(server_path)}")
    lines += ["", "## Admin vertical slices / 管理纵切片", "",
              "Imports below are direct handler → admin package edges, not exclusive ownership of an HTTP group.", ""]
    handler_files = [p for p in files(HANDLERS, {".go"}) if production(p)]
    for key, members in buckets(files("internal/admin", {".go"}), "internal/admin").items():
        target = f"github.com/zhizhishu/octopus/internal/admin/{key}"
        adapters = sorted(Path(p).stem for p in handler_files if f'"{target}"' in comments(read(p)))
        lines.append(f"- {source('internal/admin/' + key, label=key)}: " +
                     ", ".join(f"`{Path(p).name}`" for p in members))
        lines.append("  HTTP adapters: " + (", ".join(adapters) or "none"))
    descriptions = {
        "op": "authoritative persistence/cache operations; shared by slices and data plane",
        "jobs": "explicit lifecycle owner plus audit/probe background workers",
        "relay": "protected forwarding orchestration, balancing, retries and streaming",
        "transformer": "inbound/unified model/outbound protocol conversion",
        "client": "outbound transport; snapshot reads instead of op imports",
        "fingerprint": "shared fingerprint helpers", "redact": "shared redaction policy/engine",
        "prompt": "shared prompt resolution", "model": "persisted/domain structures and contracts",
        "db": "database setup and frozen migration set", "snapshot": "shared cache snapshots and narrow runtime ports",
        "requestctx": "shared authorization/routing access-plan resolution",
        "utils": "shared utility packages", "archguard": "selected import/physical-size/migration checks, not a general DAG checker",
    }
    lines += ["", "## Shared core / 受保护数据面与基础设施", ""]
    for key, description in sorted(descriptions.items()):
        path = "internal/" + key
        members = files(path, {".go"})
        subdirs = sorted({p[len(path) + 1:].split('/')[0] for p in members if '/' in p[len(path) + 1:]})
        lines.append(f"- {source(path)} ({len(members)} Go files, including tests): {description}.")
        if subdirs:
            lines.append("  Subtrees: " + ", ".join(f"`{p}/`" for p in subdirs))
    lines += ["", "## Regeneration / 更新", "", "```sh",
              "python -B scripts/gen_project_map.py --write", "python -B scripts/gen_project_map.py --check", "```",
              "", "Check is read-only: normalized LF equality → 0; missing/stale output → 1 with bounded diff.",
              "See [architecture overview](docs/architecture-overview.md) for boundaries, policy and source citations."]
    # Wrap prose/list continuations without splitting inline code or link targets.
    formatted = []
    for line in lines:
        if line.startswith(("- ", "  ")) or line.startswith("Sources:"):
            atoms = re.findall(r"\[[^]]*\]\([^)]*\)[,;:.]?|`[^`]*`[,;:.]?|\S+", line)
            rows = []
            for atom in atoms:
                if rows and len(rows[-1]) + len(atom) + 1 <= 140:
                    rows[-1] += " " + atom
                else:
                    rows.append(("  " if rows or line.startswith("  ") else "") + atom)
            formatted.extend(rows)
        else:
            formatted.append(line)
    result = "\n".join(formatted).rstrip() + "\n"
    if len(result.splitlines()) > 500:
        raise ValueError("project map exceeds 500 physical lines")
    return result


def check_output(actual, expected):
    """Pure comparison permits drift tests without modifying any file."""
    if actual is not None:
        actual = actual.replace(b"\r\n", b"\n")
    wanted = expected.encode("utf-8")
    if actual == wanted:
        return 0
    print("PROJECT_MAP.md missing or stale; run python -B scripts/gen_project_map.py --write")
    before = [] if actual is None else actual.decode("utf-8", errors="replace").splitlines(keepends=True)
    diff = list(difflib.unified_diff(before, expected.splitlines(keepends=True),
                                    fromfile="PROJECT_MAP.md (existing)", tofile="PROJECT_MAP.md (expected)"))
    print("".join(diff[:60]), end="")
    if len(diff) > 60:
        print(f"... {len(diff) - 60} more diff lines omitted")
    return 1


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--write", action="store_true", help="write PROJECT_MAP.md (default)")
    mode.add_argument("--check", action="store_true", help="compare without writing")
    args = parser.parse_args(argv)
    try:
        expected = generate()
        if args.check:
            actual = OUTPUT.read_bytes() if OUTPUT.exists() else None
            return check_output(actual, expected)
        OUTPUT.write_bytes(expected.encode("utf-8"))
        print(f"Wrote PROJECT_MAP.md ({len(expected.splitlines())} lines)")
        return 0
    except (OSError, ValueError, KeyError) as error:
        print(f"project map error: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
