"""Project map: deterministic facts about where things live in a legacy codebase.

The map answers the questions a new maintainer asks first — which URLs exist and
which class serves them, which jobs and listeners run in the background, which
tables are touched and from where — so an agent can navigate a large repository
by index instead of reading it all into context. Everything here is extracted
syntactically and is labelled as a fact with file:line; business meaning is left
to the knowledge notes the agent writes under .tmh/knowledge/.
"""
from __future__ import annotations

import re
from collections import defaultdict
from pathlib import Path

from .codeindex import mask
from .fsutil import iter_files, read_text, rel
from .jsts import map_jsts
from .symbols import meaningful

JAVA_CLASS = re.compile(r"^\s*(?:public\s+|protected\s+|private\s+)?(?:abstract\s+|final\s+|static\s+)*(class|interface|enum|@interface|record)\s+(\w+)")
CS_CLASS = re.compile(r"^\s*(?:\[[^\]]*\]\s*)*(?:public\s+|internal\s+|protected\s+|private\s+)?(?:abstract\s+|sealed\s+|static\s+|partial\s+)*(class|interface|enum|struct|record)\s+(\w+)(?:<[^>]*>)?\s*(?:\([^)]*\))?\s*(?::\s*([^{]+))?")
SPRING_MAP = re.compile(r"@(Request|Get|Post|Put|Delete|Patch)Mapping\s*(\((.*)\))?")
JAVA_METHOD = re.compile(
    r"^\s*(?:(?:public|protected|private|static|final|synchronized|abstract|native|default)\s+)*"
    r"(?:<[^();{}]+>\s+)?[\w.$]+(?:\s*<[^();{}]+>)?(?:\s*\[\s*\])*\s+(\w+)\s*\("
)
CS_METHOD = re.compile(r"^\s*public\s+(?:async\s+|virtual\s+|override\s+|static\s+)*([\w<>\[\],.? ]+)\s+(\w+)\s*\(")
IDENT = r'(?:`[^`\s]+`|"[^"\s]+"|\[[^\]\s]+\]|[A-Za-z_][\w$#]*)'
TABLE_REF = re.compile(rf"\b(?:FROM|JOIN|INTO|UPDATE|MERGE\s+INTO|DELETE\s+FROM)\s+({IDENT}(?:\s*\.\s*{IDENT})?)", re.I)
SQL_KEYWORDS = {"select", "where", "set", "values", "dual", "the", "a", "an", "table", "lateral", "unnest", "each", "if", "exists"}
MYBATIS_STMT = re.compile(r"<(select|insert|update|delete)\b[^>]*\bid\s*=\s*['\"](\w+)['\"]", re.I)


def _norm_table(t: str) -> str:
    parts = re.split(r"\.(?![^\[]*\]|[^`]*`|[^\"]*\")", t.strip())
    return parts[-1].strip().strip('`"[]').upper()


def _tables_in(sql: str) -> set[str]:
    out = set()
    for m in TABLE_REF.finditer(sql):
        t = m.group(1)
        norm = _norm_table(t)
        if norm.lower() in SQL_KEYWORDS or t.startswith(("#", "$")) or len(norm) < 2:
            continue
        out.add(norm)
    # Old-style comma joins: FROM A a, B b WHERE ...
    from_item = rf"{IDENT}(?:\s*\.\s*{IDENT})?(?:\s+(?:AS\s+)?\w+)?"
    for m in re.finditer(rf"\bFROM\s+({from_item}(?:\s*,\s*{from_item})+)", sql, re.I):
        for part in m.group(1).split(",")[1:]:
            t = part.split()[0]
            norm = _norm_table(t)
            if norm.lower() not in SQL_KEYWORDS and len(norm) >= 2:
                out.add(norm)
    return out


def _join_path(a: str, b: str) -> str:
    p = ("/" + a.strip("/") + "/" + b.strip("/")).replace("//", "/")
    return p if p != "/" or not (a or b) else "/"


def _java_declarations(text):
    """Consume leading annotations and yield the remaining declaration with its source line."""
    lines = text.splitlines()
    pending = []
    i = 0
    annotation = re.compile(r"@(?!interface\b)[\w.]+")
    tokens = re.compile(r'"(?:[^"\\]|\\.)*"|\'(?:[^\'\\]|\\.)*\'|[()]')
    while i < len(lines):
        line = lines[i].strip()
        i += 1
        while (match := annotation.match(line)):
            end = match.end()
            rest = line[end:].lstrip()
            if rest.startswith("("):
                parts = [line[:end]]
                depth = 0
                while True:
                    for token in tokens.finditer(rest):
                        depth += (token[0] == "(") - (token[0] == ")")
                        if depth == 0:
                            break
                    if depth == 0:
                        parts.append(rest[:token.end()])
                        rest = rest[token.end():].lstrip()
                        break
                    parts.append(rest)
                    if i == len(lines):
                        return
                    rest = lines[i]
                    i += 1
                pending.append(" ".join(parts))
            else:
                pending.append(line[:end])
            line = rest
        if line:
            yield i, line, pending
            pending = []


def _mapping_paths(args):
    string = r'"(?:[^"\\]|\\.)*"'
    paths = re.search(r'(?:\b(?:path|value)\s*=\s*|^\s*)(\{(?:[^}"]|%s)*\}|%s)' % (string, string), args)
    if paths:
        return [s[1:-1] for s in re.findall(string, paths[1])] or [""]
    return [""]


def map_java(rp: str, text: str, m: dict) -> None:
    masked_braces = mask(text, strings=True).splitlines()
    text = mask(text, strings=False)
    # Stack items: [body_depth, entered_body, class_name, is_controller, class_paths, class_verbs]
    class_stack: list[list] = []
    pkg = ""
    depth = 0
    prev_line_idx = 0

    def _sync_depth_to(target_line: int) -> None:
        nonlocal depth, prev_line_idx
        while prev_line_idx < target_line - 1 and prev_line_idx < len(masked_braces):
            ln_m = masked_braces[prev_line_idx]
            prev_line_idx += 1
            for ch in ln_m:
                if ch == "{":
                    depth += 1
                    for entry in class_stack:
                        if not entry[1] and depth >= entry[0]:
                            entry[1] = True
                elif ch == "}":
                    depth = max(0, depth - 1)
                    while class_stack and class_stack[-1][1] and depth < class_stack[-1][0]:
                        class_stack.pop()

    for i, line, pending in _java_declarations(text):
        _sync_depth_to(i)
        if line.startswith("package "):
            pkg = line[8:].rstrip(";").strip()
        cm = JAVA_CLASS.match(line)
        if cm:
            cname = cm.group(2)
            fq = (pkg + "." if pkg else "") + cname
            m["symbols"][cname].append({"file": rp, "line": i, "kind": cm.group(1), "fqn": fq})
            annos = " ".join(pending)
            is_ctrl = "@RestController" in annos or "@Controller" in annos
            c_paths = [""]
            c_verbs = ["ANY"]
            for a in pending:
                sm = SPRING_MAP.search(a)
                if sm and sm.group(1) == "Request" and sm.group(3):
                    c_paths = _mapping_paths(sm.group(3))
                    c_verbs = re.findall(r"\bRequestMethod\.(\w+)", sm.group(3)) or ["ANY"]
            ws = re.search(r"@WebServlet\s*\((.*)\)", annos)
            if ws:
                ws_paths = _mapping_paths(ws.group(1))
                if ws_paths == [""] and ws.group(1).strip():
                    ws_paths = [ws.group(1).strip()[:80]]
                for wsp in ws_paths:
                    m["endpoints"].append({"method": "ANY", "path": wsp or "/" + cname, "handler": fq, "file": rp, "line": i, "stack": "servlet"})
            if "@Service" in annos:
                m["services"].append({"class": fq, "file": rp, "line": i})
            if "@Entity" in annos:
                tm = re.search(r"@Table\s*\(\s*name\s*=\s*\"(\w+)\"", annos)
                en = re.search(r"@Entity\s*\(\s*(?:name\s*=\s*)?\"(\w+)\"", annos)
                table = (tm.group(1) if tm else en.group(1) if en else cname).upper()
                m["entities"].append({"class": fq, "table": table, "file": rp, "line": i, "jpql": en.group(1) if en else cname})
                m["tables"][table].add(rp)
            if re.search(r"\b(implements\s+[\w, ]*\bJob\b|extends\s+QuartzJobBean)", line):
                m["jobs"].append({"kind": "Quartz", "class": fq, "file": rp, "line": i, "schedule": ""})
            if re.search(r"implements\s+[\w, ]*\bMessageListener\b", line):
                m["listeners"].append({"kind": "JMS MessageListener", "class": fq, "file": rp, "line": i, "target": ""})
            if re.search(r"extends\s+(HttpServlet|Action|DispatchAction|ActionSupport)\b", line):
                m["entrypoints"].append({"kind": "Servlet/Action 类", "class": fq, "file": rp, "line": i})
            class_stack.append([depth + 1, False, cname, is_ctrl, c_paths, c_verbs])
            _sync_depth_to(i + 1)
            continue
        if pending and class_stack:
            _, _, current_class, is_controller, class_paths, class_verbs = class_stack[-1]
            annos = " ".join(pending)
            mm = JAVA_METHOD.match(line) if len(line) <= 2000 else None
            if mm:
                method = mm.group(1)
                if is_controller:
                    for a in pending:
                        sm = SPRING_MAP.search(a)
                        if not sm:
                            continue
                        verb = sm.group(1).upper()
                        args = sm.group(3) or ""
                        verbs = (re.findall(r"\bRequestMethod\.(\w+)", args) or class_verbs) if verb == "REQUEST" else [verb]
                        for prefix in class_paths:
                            for sub in _mapping_paths(args):
                                for http_method in verbs:
                                    m["endpoints"].append({"method": http_method, "path": _join_path(prefix, sub),
                                                           "handler": "%s.%s" % (current_class, method), "file": rp,
                                                           "line": i, "stack": "spring"})
                sch = re.search(r"@Scheduled\s*\((.*)\)", annos)
                if sch:
                    m["jobs"].append({"kind": "@Scheduled", "class": "%s.%s" % (current_class, method), "file": rp, "line": i, "schedule": sch.group(1)[:80]})
                lis = re.search(r"@(Kafka|Rabbit|Jms|RocketMQMessage)Listener\s*\((.*)\)", annos)
                if lis:
                    m["listeners"].append({"kind": lis.group(1), "class": "%s.%s" % (current_class, method), "file": rp, "line": i, "target": lis.group(2)[:80]})
                ws = re.search(r"@WebServlet\s*\((.*)\)", annos)
                if ws:
                    m["endpoints"].append({"method": "ANY", "path": ws.group(1)[:80], "handler": current_class, "file": rp, "line": i, "stack": "servlet"})
        _sync_depth_to(i + 1)

    for t in _tables_in(_sql_strings(text)):
        m["tables"][t].add(rp)


def _sql_strings(text: str) -> str:
    """Concatenate string literals (including Java text blocks) that look like SQL."""
    lits = [
        g1 if g1 else g2
        for g1, g2 in re.findall(r'"""((?:\\[\s\S]|(?!"")[^\\])*)"""|"((?:[^"\\\n]|\\.)*)"', text)
    ]
    return "\n".join(l for l in lits if re.search(r"\b(select|insert|update|delete|replace|merge)\b", l, re.I))


def map_mybatis(rp: str, text: str, m: dict) -> None:
    ns = re.search(r"<mapper\b[^>]*\bnamespace\s*=\s*['\"]([^'\">]+)['\"]", text)
    if not ns:
        return
    stmts = []
    for mm in MYBATIS_STMT.finditer(text):
        line = text.count("\n", 0, mm.start()) + 1
        end = re.search(r"</%s>" % mm.group(1), text[mm.end():], re.I)
        body = text[mm.end(): mm.end() + end.start()] if end else ""
        tables = sorted(_tables_in(body))
        stmts.append({"id": mm.group(2), "kind": mm.group(1).lower(), "line": line, "tables": tables})
        for t in tables:
            m["tables"][t].add(rp)
    m["data_access"].append({"kind": "MyBatis", "namespace": ns.group(1), "file": rp, "statements": stmts})


def map_xml_config(rp: str, text: str, m: dict) -> None:
    name = rp.rsplit("/", 1)[-1]
    if name == "web.xml":
        servlets = dict(re.findall(r"<servlet>\s*<servlet-name>([^<]+)</servlet-name>\s*<servlet-class>([^<]+)</servlet-class>", text, re.S))
        for sname, url in re.findall(r"<servlet-mapping>\s*<servlet-name>([^<]+)</servlet-name>\s*<url-pattern>([^<]+)</url-pattern>", text, re.S):
            m["endpoints"].append({"method": "ANY", "path": url.strip(), "handler": servlets.get(sname, sname).strip(), "file": rp, "line": 0, "stack": "web.xml"})
        for fl in re.findall(r"<filter-class>([^<]+)</filter-class>", text):
            m["entrypoints"].append({"kind": "Filter", "class": fl.strip(), "file": rp, "line": 0})
    if name.startswith("struts") and name.endswith(".xml"):
        for attrs in re.findall(r"<action\s+([^>]+)>", text):
            nm = re.search(r"(?:name|path)\s*=\s*\"([^\"]+)\"", attrs)
            cl = re.search(r"(?:class|type)\s*=\s*\"([^\"]+)\"", attrs)
            if nm:
                m["endpoints"].append({"method": "ANY", "path": nm.group(1), "handler": cl.group(1) if cl else "", "file": rp, "line": 0, "stack": "struts"})
    for cron in re.findall(r"cronExpression\"?\s*(?:value\s*=\s*)?[>\"]\s*([^<\"]+)", text):
        m["jobs"].append({"kind": "XML cron", "class": "", "file": rp, "line": 0, "schedule": cron.strip()})


def map_csharp(rp: str, text: str, m: dict) -> None:
    lines = text.splitlines()
    ns = ""
    current = ""
    is_ctrl = False
    route_prefix = ""
    pending: list[str] = []
    for i, line in enumerate(lines, 1):
        s = line.strip()
        nm = re.match(r"namespace\s+([\w.]+)", s)
        if nm:
            ns = nm.group(1)
        while s.startswith("["):
            attr = re.match(r'\[(?:"[^"]*"|[^\]"])*\]', s)
            if not attr:
                break
            pending.append(attr[0])
            s = s[attr.end():].lstrip()
            line = s
        if not s:
            continue
        cm = CS_CLASS.match(line)
        if cm:
            kind, name, bases = cm.group(1), cm.group(2), (cm.group(3) or "")
            fq = (ns + "." if ns else "") + name
            m["symbols"][name].append({"file": rp, "line": i, "kind": kind, "fqn": fq})
            annos = " ".join(pending)
            if not current or kind == "class":
                current = name
                is_ctrl = bool(re.search(r"\b(Controller|ApiController|ControllerBase)\b", bases)) or name.endswith("Controller") and ("Controller" in bases or not bases.strip())  # base class may sit on the next line
                rp_m = re.search(r"\[(?:RoutePrefix|Route)\(\s*\"([^\"]*)\"", annos)
                route_prefix = rp_m.group(1).replace("[controller]", name[:-10] if name.endswith("Controller") else name) if rp_m else ""
            if re.search(r"\bServiceBase\b", bases):
                m["jobs"].append({"kind": "Windows Service", "class": fq, "file": rp, "line": i, "schedule": ""})
            if re.search(r"\b(BackgroundService|IHostedService)\b", bases):
                m["jobs"].append({"kind": "HostedService", "class": fq, "file": rp, "line": i, "schedule": ""})
            if re.search(r"\bIJob\b", bases):
                m["jobs"].append({"kind": "Quartz.NET", "class": fq, "file": rp, "line": i, "schedule": ""})
            if re.search(r"\bDbContext\b", bases):
                m["data_access"].append({"kind": "EF DbContext", "namespace": fq, "file": rp, "statements": []})
            if "[ServiceContract" in annos:
                m["entrypoints"].append({"kind": "WCF 契约", "class": fq, "file": rp, "line": i})
            tm = re.search(r"\[(?:[\w.]*\.)?(?:Sugar)?Table(?:Attribute)?\(\s*\"(\w+)\"", annos)  # EF [Table] / SqlSugar [SugarTable]
            if tm:
                m["entities"].append({"class": fq, "table": tm.group(1).upper(), "file": rp, "line": i})
                m["tables"][tm.group(1).upper()].add(rp)
            pending = []
            continue
        mm = CS_METHOD.match(line)
        if not mm and current and ("[OperationContract" in " ".join(pending) or "[WebMethod" in " ".join(pending)):
            im = re.match(r"^\s*(?:public\s+)?([\w<>\[\],.? ]+)\s+(\w+)\s*\(", line)
            mm = im
        if mm and current:
            annos = " ".join(pending)
            ret, meth = mm.group(1), mm.group(2)
            if is_ctrl and not re.search(r"\bNonAction(?:Attribute)?\b", annos) and (re.search(r"ActionResult|IHttpActionResult|IActionResult|JsonResult|HttpResponseMessage|ViewResult", ret)
                            or re.search(r"\[Http(Get|Post|Put|Delete|Patch)\b", annos)):  # ASP.NET Core actions returning their own types
                verb = re.search(r"\[Http(Get|Post|Put|Delete|Patch)", annos)
                route = re.search(r"\[(?:Route|Http\w+)\(\s*\"([^\"]*)\"", annos)
                ctrl = current[:-10] if current.endswith("Controller") else current
                path = route.group(1) if route else (route_prefix if verb and route_prefix else route_prefix + "/" + meth if route_prefix else "/%s/%s" % (ctrl, meth))  # [HttpGet] with no template: the controller's route
                if route and route_prefix and not path.startswith(("~", "/")):
                    path = route_prefix + "/" + path
                m["endpoints"].append({"method": verb.group(1).upper() if verb else "ANY", "path": "/" + path.lstrip("~/"), "handler": "%s.%s" % (current, meth), "file": rp, "line": i, "stack": "aspnet"})
            if "[OperationContract" in annos or "[WebMethod" in annos:
                m["endpoints"].append({"method": "SOAP", "path": meth, "handler": "%s.%s" % (current, meth), "file": rp, "line": i, "stack": "wcf/asmx"})
            pending = []
        elif s and not s.startswith("["):
            pending = []
        dm = re.search(r"DbSet<(\w+)>\s+(\w+)", line)
        if dm:
            m["tables"][dm.group(2).upper()].add(rp)
    for t in _tables_in(_sql_strings(text)):
        m["tables"][t].add(rp)


def map_webforms(rp: str, text: str, m: dict) -> None:
    head = re.search(r"<%@\s*(Page|Control|WebService|ServiceHost)([^%]*)%>", text)
    if head:
        inh = re.search(r"(?:Inherits|Class|Service)=\"([^\"]+)\"", head.group(2))
        m["endpoints"].append({"method": "ANY", "path": "/" + rp, "handler": inh.group(1) if inh else "", "file": rp, "line": 1, "stack": "webforms"})


def map_sql_file(rp: str, text: str, m: dict) -> None:
    for t in _tables_in(text):
        m["tables"][t].add(rp)
    ident = r'(?:"[^"]+"|`[^`]+`|\[[^\]]+\]|[\w$#]+)'
    ddl = (r"\bCREATE\s+(?:OR\s+REPLACE\s+)?(PROCEDURE|FUNCTION|PACKAGE(?:\s+BODY)?|TRIGGER|VIEW|TABLE)"
           rf"\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:{ident}\s*\.\s*)*({ident})")
    for mm in re.finditer(ddl, text, re.I):
        line = text.count("\n", 0, mm.start()) + 1
        name = mm.group(2).strip('`"[]').upper()
        m["db_objects"].append({"kind": mm.group(1).upper(), "name": name, "file": rp, "line": line})


MAP_SUFFIXES = (".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs", ".prisma", ".go", ".java", ".xml", ".cs", ".vb", ".aspx", ".ascx", ".asmx", ".svc", ".sql", ".properties", ".yml", ".yaml", ".config", ".json", ".py")
LIST_KEYS = ("endpoints", "entrypoints", "jobs", "listeners", "services", "entities", "data_access", "db_objects", "configs", "diagnostics")


def map_file(rp: str, name: str, suf: str, text: str | None) -> dict:
    """Facts contributed by one file (independent of every other file, so it can be cached)."""
    m: dict = {k: [] for k in LIST_KEYS}
    m["tables"] = defaultdict(set)
    m["symbols"] = defaultdict(list)
    if suf == ".py":
        from .python_index import parse
        part = parse(rp, text)
        m["diagnostics"].extend(part["diagnostics"])
        m["endpoints"].extend(part["endpoints"])
        for tbl in part.get("tables", []):
            table = _norm_table(tbl["name"])
            m["tables"][table].add(rp)
            m["db_objects"].append({"kind": tbl.get("kind", "TABLE"), "name": table, "file": rp, "line": tbl.get("line", 0)})
            if tbl.get("class"):
                m["entities"].append({"class": tbl["class"], "table": table, "file": rp, "line": tbl.get("line", 0)})
        for cls in part["classes"]:
            for name, methods in cls["methods"].items():
                for method in methods:
                    m["symbols"][name].append({"file": rp, "line": method["line"], "class": cls["name"],
                                                "kind": "function", "fqn": cls["name"] + "." + name})
                    for sql in method["python_sql"]:
                        for table in _tables_in(sql["sql"]):
                            m["tables"][table].add(rp)
                        ddl = re.match(rf"\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:{IDENT}\s*\.\s*)*({IDENT})", sql["sql"], re.I)
                        if ddl:
                            table = _norm_table(ddl.group(1))
                            m["tables"][table].add(rp)
                            m["db_objects"].append({"kind": "TABLE", "name": table, "file": rp, "line": sql["line"]})
    if text is not None:
        if suf in (".js", ".ts", ".jsx", ".tsx", ".mjs", ".cjs", ".prisma"):
            map_jsts(rp, text, m)
        elif suf == ".java":
            map_java(rp, text, m)
        elif suf == ".go":
            from .golang import map_go
            if not rp.endswith("_test.go"):
                map_go(rp, text, m)
        elif suf == ".xml":
            if "<mapper" in text:
                map_mybatis(rp, text, m)
            map_xml_config(rp, text, m)
        elif suf in (".cs",):
            map_csharp(rp, text, m)
        elif suf in (".aspx", ".ascx", ".asmx", ".svc"):
            map_webforms(rp, text, m)
        elif suf == ".sql":
            map_sql_file(rp, text, m)
        name = name.lower()
        if (name.startswith(("application", "bootstrap", "appsettings", "web.config", "app.config", "jdbc", "db", "datasource"))
                and suf in (".properties", ".yml", ".yaml", ".config", ".json", ".xml")):
            m["configs"].append(rp)
    m["tables"] = {k: sorted(v) for k, v in m["tables"].items()}
    m["symbols"] = {k: v for k, v in m["symbols"].items() if meaningful(k)}
    return m


def _valid_map_part(part) -> bool:
    if not isinstance(part, dict):
        return False
    for key in LIST_KEYS:
        rows = part.get(key)
        item_type = str if key == "configs" else dict
        if not isinstance(rows, list) or not all(isinstance(row, item_type) for row in rows):
            return False
    required = {"endpoints": ("method", "path", "handler", "stack"), "entrypoints": ("kind", "class"),
                "jobs": ("kind", "class"), "listeners": ("kind", "class"), "services": ("class",),
                "entities": ("class", "table"), "data_access": ("kind", "namespace"), "db_objects": ("kind", "name")}
    for key, fields in required.items():
        for row in part[key]:
            if not all(isinstance(row.get(field), str) for field in ("file", *fields)):
                return False
            if key != "data_access" and not isinstance(row.get("line"), int):
                return False
    for row in part["data_access"]:
        statements = row.get("statements")
        if not isinstance(statements, list) or not all(isinstance(st, dict) and isinstance(st.get("id"), str)
                                                        and isinstance(st.get("tables"), list) for st in statements):
            return False
    for key, item_type in (("tables", str), ("symbols", dict)):
        groups = part.get(key)
        if not isinstance(groups, dict) or not all(
            isinstance(rows, list) and all(isinstance(row, item_type) for row in rows)
            for rows in groups.values()
        ):
            return False
    return True


def build_map(root: Path, cache=None) -> dict:
    root = root.resolve()
    m: dict = {k: [] for k in LIST_KEYS}
    tables: dict = defaultdict(set)
    symbols: dict = defaultdict(list)
    for p in iter_files(root):
        suf = p.suffix.lower()
        if suf not in MAP_SUFFIXES:
            continue
        rp = rel(root, p)
        if cache is not None:
            try:
                part = cache.get("map-v2", rp, p, lambda text: map_file(rp, p.name, suf, text))
            except (ValueError, TypeError):
                part = None
            if not _valid_map_part(part):
                part = map_file(rp, p.name, suf, read_text(p))
        else:
            part = map_file(rp, p.name, suf, read_text(p))
        if not part:
            continue
        for k in LIST_KEYS:
            m[k].extend(part.get(k, []))
        for t, files in part["tables"].items():
            tables[t].update(files)
        for k, v in part["symbols"].items():
            symbols[k].extend(v)
    over = {e["class"]: e["table"] for e in m["entities"] if e.get("override")}
    if over:  # Go: TableName() declared in another file than its struct
        for e in m["entities"]:
            if e["class"] in over and not e.get("override"):
                e["table"] = over[e["class"]]
        m["entities"] = [e for e in m["entities"] if not e.get("override")]
    struts_supplement(root, m, cache)
    m["tables"] = {k: sorted(v) for k, v in sorted(tables.items())}
    m["symbols"] = {k: v for k, v in sorted(symbols.items()) if meaningful(k)}
    return m


_STRUTS_PKG_CONSTS = ("struts.convention.package.locators.basePackage", "struts.convention.action.packages")


def struts_supplement(root: Path, m: dict, cache=None) -> None:
    """Struts Convention/Gboat entry candidates; no invented URLs.

    XML-declared actions replace the legacy regex extraction. Action methods in
    configured convention packages become labelled candidates pending verification,
    not verified HTTP routes."""
    import xml.etree.ElementTree as ET
    from . import codeindex
    files = list(iter_files(root))
    configs, explicit, diagnostics, parsed_xml = [], [], [], set()
    for path in files:
        if not (path.name.startswith("struts") and path.suffix.lower() == ".xml"):
            continue
        rp = rel(root, path)
        text = read_text(path) or ""
        try:
            tree = ET.fromstring(text)
        except ET.ParseError:
            diagnostics.append({"file": rp, "reason": "Struts XML could not be parsed; legacy extraction retained"})
            continue
        parsed_xml.add(rp)
        module = rp.split("/src/")[0] + "/" if "/src/" in rp else ""
        packages = []
        for node in tree.iter("constant"):
            if node.get("name") in _STRUTS_PKG_CONSTS:
                packages.extend(p.strip() for p in (node.get("value") or "").split(",") if re.fullmatch(r"[\w.]+", p.strip()))
        if packages:
            configs.append((module, packages, rp))
        for package in tree.iter("package"):
            namespace = package.get("namespace", "")
            for action in package.findall("action"):
                name, cls = action.get("name", ""), action.get("class", "")
                method = action.get("method") or "execute"
                if not (re.fullmatch(r"[\w.]+", cls) and re.fullmatch(r"[A-Za-z_$][\w$]*", method) and name and "*" not in name):
                    diagnostics.append({"file": rp, "reason": "Dynamic/wildcard/bean Struts action requires explicit resolution", "action": name})
                    continue
                explicit.append({"method": "ANY", "path": "/" + "/".join(x.strip("/") for x in (namespace, name) if x.strip("/")),
                                 "handler": cls + "." + method, "file": rp, "line": 0, "stack": "struts",
                                 "registration": "Struts XML action: " + rp,
                                 "limitations": ["HTTP verb and action extension depend on runtime Struts configuration"]})
    if not parsed_xml and not diagnostics:
        return
    m["endpoints"] = [e for e in m["endpoints"] if not (e.get("stack") == "struts" and e["file"] in parsed_xml)] + explicit
    seen = {(e["handler"], e["file"]) for e in m["endpoints"]}
    count = 0
    for path in files:
        if not path.name.endswith("Action.java"):
            continue
        rp = rel(root, path)
        eligible = [c for c in configs if not c[0] or rp.startswith(c[0])]
        if not eligible:
            continue
        text = read_text(path) or ""
        parsed = (cache.get("index", rp, path, lambda value: codeindex.parse_source(rp, value or "", "java"))
                  if cache is not None else codeindex.parse_source(rp, text, "java"))
        lines = codeindex.mask(text, strings=False).splitlines()
        for cls in parsed or []:
            package = cls["fqn"].rsplit(".", 1)[0]
            evidence = [c[2] for c in eligible if any(package == p or package.startswith(p + ".") for p in c[1])]
            if not evidence or cls["kind"] != "class" or not cls["name"].endswith("Action"):
                continue
            for name, methods in cls["methods"].items():
                if name.startswith(("get", "set", "is")) and name != "execute":
                    continue
                if name in ("validate", "prepare", "input", "toString", "hashCode", "clone", "finalize"):
                    continue
                for method in methods:
                    if method.get("abstract") or method.get("params"):
                        continue
                    signature = "\n".join(lines[method["line"] - 1:method.get("body_line", method["line"])]).split("{", 1)[0]
                    if not re.search(r"\bpublic\s+(?:(?:final|synchronized)\s+)*(?:String|java\.lang\.String|void)\s+" + re.escape(name) + r"\s*\(", signature):
                        continue
                    handler = cls["fqn"] + "." + name
                    if (handler, rp) in seen:
                        continue
                    seen.add((handler, rp))
                    m["endpoints"].append({"method": "CANDIDATE", "path": "struts:" + handler, "handler": handler,
                                           "file": rp, "line": method["line"], "stack": "struts-convention",
                                           "scope": "source-backed-action-candidate", "registration": evidence[0],
                                           "limitations": ["Candidate action method in a configured Struts package; URL, allowed methods and runtime exposure are not verified"],
                                           "candidate_class": cls["name"]})
                    count += 1
    m["struts_analysis"] = {"convention_candidates": count, "explicit_actions": len(explicit),
                            "configuration_files": [c[2] for c in configs], "limitations": diagnostics}
