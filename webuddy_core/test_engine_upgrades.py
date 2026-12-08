"""Regression tests for Task 1 (graph/SQL/SM/KB/evidence), Task 2 (risk/MCP/CLI), and Task 3 (review-context/scanner)."""
from __future__ import annotations

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

from tmh import (
    cli,
    context,
    evidence,
    flow,
    fsutil,
    graph,
    index_source,
    kb,
    kb_structure,
    kbqa,
    mapper,
    polyglot_structure,
    query,
    review_context,
    risk,
    scanner,
)
from tmh.jsts import map_jsts
from tmh.mcp_server import TMHMCPServer

try:
    from tmh import bridge
except ImportError:
    import bridge  # type: ignore


def _git_init(repo: Path) -> None:
    subprocess.run(["git", "init"], cwd=str(repo), check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    subprocess.run(["git", "config", "user.email", "tmh@example.com"], cwd=str(repo), check=True)
    subprocess.run(["git", "config", "user.name", "TMH Tester"], cwd=str(repo), check=True)


def _git_commit(repo: Path, msg: str) -> str:
    subprocess.run(["git", "add", "-A"], cwd=str(repo), check=True)
    subprocess.run(["git", "commit", "-m", msg], cwd=str(repo), check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=str(repo), text=True).strip()


class TestTask1EngineP0Fixes(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def put(self, rel: str, text: str) -> Path:
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")
        return p

    def test_sql_quoted_tables_cte_insert_replace_and_mybatis_java_textblock(self) -> None:
        self.put(
            "schema.sql",
            """
            CREATE TABLE `orders` (
                id INT PRIMARY KEY, -- trailing paren (comment)
                user_id INT,
                status INT,
                FOREIGN KEY (user_id) REFERENCES `users` (id)
            );
            CREATE TABLE [dbo].[audit_logs] (id INT PRIMARY KEY, action TEXT);
            CREATE TABLE "pg_sessions" (id INT PRIMARY KEY, token TEXT);
            """,
        )
        self.put(
            "mapper/OrderMapper.xml",
            """<mapper namespace="com.demo.OrderMapper">
                <update id="markPaid">
                    WITH cte_recent AS (SELECT id FROM `orders` WHERE status = 1)
                    INSERT OR REPLACE INTO `orders` (id, status)
                    VALUES (#{id}, 2)
                </update>
                <update id="patchItem">
                    UPDATE "pg_sessions"
                    <set>token = #{token}</set>
                    WHERE id = #{id}
                </update>
            </mapper>""",
        )
        self.put(
            "src/main/java/com/demo/OrderServlet.java",
            """package com.demo;
import javax.servlet.annotation.WebServlet;
@WebServlet("/servlet/orders")
public class OrderServlet {
    private static class InnerHelper {
        void help() {}
    }
    public void doPost() {
        String q = \"\"\"
            UPDATE `orders` SET status = 3 WHERE status = 1
        \"\"\";
    }
}
@Mapper
interface AnnoOrderMapper {
    @Select("SELECT * FROM audit_logs WHERE id = #{id}")
    void findAudit(int id);
}
""",
        )
        m = mapper.build_map(self.root)
        self.assertIn("ORDERS", m["tables"])
        self.assertIn("AUDIT_LOGS", m["tables"])
        self.assertIn("PG_SESSIONS", m["tables"])
        # InnerHelper after @WebServlet must NOT erase servlet endpoint detection
        eps = [e["path"] for e in m["endpoints"]]
        self.assertTrue(any("/servlet/orders" in ep for ep in eps), eps)

        fl = flow.build_flows(self.root, m)
        all_tbl_refs = {ref["table"] for f in fl["flows"] for ref in f.get("tables", [])}
        self.assertNotIn("cte_recent", all_tbl_refs)

        ddl_cols, ddl_fks = bridge._parse_table_ddl(
            "CREATE TABLE `orders` (\n"
            "  id INT PRIMARY KEY, -- trailing paren (comment)\n"
            "  user_id INT,\n"
            "  status INT,\n"
            "  FOREIGN KEY (user_id) REFERENCES `users` (id)\n"
            ");",
            {"orders": "orders", "users": "users"},
        )
        col_names = [c["name"] for c in ddl_cols]
        self.assertIn("id", col_names)
        self.assertIn("status", col_names)
        self.assertTrue(any(fk["to_table"] == "users" for fk in ddl_fks), ddl_fks)

    def test_polyglot_case_unification_negative_guards_and_unforged_verified(self) -> None:
        from collections import defaultdict

        self.put("ddl.sql", "CREATE TABLE Orders (id INT PRIMARY KEY, status VARCHAR(20));\n")
        self.put(
            "app/service.ts",
            """
export function advance(order: any) {
    if (order.status !== 'CANCELLED') {
        throw new Error('bad');
    }
    const localObj = { status: 'PLAIN_OBJ', self: 'ignored' };
    this.status = 'THIS_FIELD';
    order.status = 'PAID';
}
""",
        )
        tmp_m = {"endpoints": [], "symbols": defaultdict(list), "tables": defaultdict(set)}
        map_jsts("app\\api\\checkout\\[id]\\route.ts", "export async function POST() { return null; }\n", tmp_m)
        self.assertTrue(any("/api/checkout/[id]" in ep["path"] for ep in tmp_m["endpoints"]), tmp_m["endpoints"])

        prop = polyglot_structure.extract_polyglot_proposal(self.root)
        self.assertIn("Orders", [t["name"] for t in prop["tables"]])
        self.assertNotEqual(prop.get("verified"), True)
        built = polyglot_structure.build_polyglot_structure(self.root)
        self.assertNotEqual(built.get("verified"), True)
        for sm in built.get("state_machines", []):
            states = set(sm.get("states", []))
            self.assertNotIn("CANCELLED", states)
            self.assertNotIn("PLAIN_OBJ", states)
            self.assertNotIn("THIS_FIELD", states)

    def test_python_dual_import_decorators_and_routes(self) -> None:
        self.put("pkg/__init__.py", "")
        self.put("pkg/a.py", "def helper_a():\n    return 1\n")
        self.put("pkg/b.py", "def helper_b():\n    return 2\n")
        self.put(
            "pkg/api.py",
            """from fastapi import APIRouter
import pkg.a
import pkg.b
router = APIRouter()

class Service:
    @staticmethod
    def run():
        return pkg.a.helper_a() + pkg.b.helper_b()

@router.post('/api/v1/items')
def create_item():
    return Service.run()
""",
        )
        from tmh import python_index
        m = mapper.build_map(self.root)
        eps = [e["path"] for e in m["endpoints"]]
        self.assertTrue(any("/api/v1/items" in ep for ep in eps), eps)
        parsed = python_index.parse("pkg/api.py", (self.root / "pkg/api.py").read_text(encoding="utf-8"))
        calls = {
            c.get("import_target") or c.get("target") or c.get("call") or ""
            for cls in parsed.get("classes", [])
            for mlist in cls.get("methods", {}).values()
            for meth in (mlist if isinstance(mlist, list) else [mlist])
            for c in meth.get("python_calls", [])
        }
        self.assertTrue(any("helper_a" in c for c in calls), calls)
        self.assertTrue(any("helper_b" in c for c in calls), calls)
        self.assertTrue(any("Service.run" in c for c in calls), calls)

    def test_fsutil_packages_workflows_properties_and_index_source(self) -> None:
        self.put("packages/core/mod.py", "def fn():\n    return 1\n")
        self.put(".github/workflows/ci.yml", "name: ci\n")
        self.put("config/messages.properties", "greeting=\\u4f60\\u597d\\u4e16\\u754c\n")
        resolved_root = self.root.resolve()
        walked = {os.path.relpath(p, resolved_root).replace(os.sep, "/") for p in fsutil.walk_entries(self.root)}
        self.assertIn("packages/core/mod.py", walked)
        self.assertIn(".github/workflows/ci.yml", walked)
        decoded = fsutil.decode_file(self.root / "config/messages.properties", (self.root / "config/messages.properties").read_bytes())
        self.assertIn("你好世界", decoded or "")

        _git_init(self.root)
        _git_commit(self.root, "init")
        digest1 = index_source.digest_root(self.root)
        self.assertEqual(len(digest1), 64)
        self.put("packages/core/mod.py", "def fn():\n    return 2\n")
        digest2 = index_source.digest_root(self.root)
        self.assertNotEqual(digest1, digest2)

    def test_kb_confirm_triage_ipport_impact_search_statecharts_and_evidence(self) -> None:
        self.put("service.py", "def process_order():\n    return 'ok'\n")
        self.put("routes.py", "from fastapi import FastAPI\napp = FastAPI()\n@app.post('/api/process')\ndef endpoint():\n    return process_order()\n")
        self.put("state.py", "ORDER_FLOW = {'INIT': ['PAID'], 'PAID': ['SHIPPED']}\n")
        self.put("redis.conf", "upstream = 127.0.0.1:6379\n")
        _git_init(self.root)
        commit_sha = _git_commit(self.root, "init app")

        ov = bridge._scan(str(self.root))
        self.assertTrue(ov["built"])
        imp = query.impact(self.root, "/api/process")
        self.assertTrue(imp.get("target") or imp.get("flows") is not None)

        # Generic token like 'py' must not match whole repository in bridge._impact
        bad_imp = bridge._impact(str(self.root), "py")
        self.assertEqual(bad_imp.get("blindSpots") and isinstance(bad_imp, dict), True)

        # Write pitfalls.md and confirm search indexes it
        kdir = self.root / ".tmh" / "knowledge"
        kdir.mkdir(parents=True, exist_ok=True)
        self.put(".tmh/knowledge/pitfalls.md", "# 历史踩坑\n- 禁止调用 `legacy_unsafe()`，请迁移至新版。\n")
        sr = context.search(self.root, "legacy_unsafe", limit=10)
        self.assertTrue(any("pitfalls.md" in (item.get("file") or "") for _, item in sr), sr)

        # kb_structure REFERENCE must not treat 127.0.0.1:6379 as a file:line ref
        refs = [m[0] for m in kb_structure.REFERENCE.findall("连接到 127.0.0.1:6379 Redis 实例，见 service.py:1。\n")]
        self.assertNotIn("127.0.0.1", refs)
        self.assertIn("service.py", refs)

        # kbqa.triage ignores ## 业务方答复 boilerplate 【待确认】
        reg = kb.load_registry(self.root)
        flow_pages = [pid for pid in reg if pid.startswith("flow:")]
        if flow_pages:
            fpid = flow_pages[0]
            fp = kb.page_path(self.root, fpid)
            txt = fp.read_text(encoding="utf-8")
            # Remove real facts/markers and add only the boilerplate answer note
            cleaned = txt.replace("【待确认】", "").replace("【推断】", "")
            cleaned += "\n## 业务方答复\n（业务方的原话，修订页面时据此改正文和【待确认】标记；本节保留，不要改写。）\n"
            fp.write_text(cleaned, encoding="utf-8")
            reg[fpid]["status"] = kb.STATUS_OK
            kb.save_registry(self.root, reg, _atomic=True)
            tr = kbqa.triage(self.root, "process", use_model=False)
            self.assertFalse(any("【待确认】" in r for r in tr.get("reasons", [])), tr)

        # evidence checks gitCommit + predicate.summary integrity and rejects empty chain
        empty_stmt = evidence.statement("empty", [], {"findings": 0}, commit=commit_sha)
        empty_status, empty_issues = evidence.verify_statement(empty_stmt)
        self.assertEqual(empty_status, "bad", empty_issues)

        ev_path = self.root / ".tmh/evidence/chain.jsonl"
        evidence.append(ev_path, "scan", "tester", {"file": "service.py"})
        recs = evidence.read(ev_path)
        stmt = evidence.statement(
            "demo",
            recs,
            {"findings": 0},
            commit=commit_sha,
        )
        status, issues = evidence.verify_statement(stmt)
        self.assertEqual(status, "consistent", (status, issues))
        tampered = json.loads(json.dumps(stmt))
        tampered["predicate"]["summary"] = {"findings": 999}
        bad_status, bad_issues = evidence.verify_statement(tampered)
        self.assertEqual(bad_status, "bad", (bad_status, bad_issues))


class TestTask2RiskMCPAndCLI(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def put(self, rel: str, text: str) -> Path:
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")
        return p

    def test_409_false_exemptions_sealed(self) -> None:
        cases = [
            # JS ASI semantic break (newline after return changes runtime value)
            ("app.js", "function f(a){ return\n a; }\n", "function f(a){ return a; }\n"),
            # Go channel receive vs negative comparison
            ("chan.go", "package main\nfunc f(a chan int, b int){ _ = a <- b }\n", "package main\nfunc f(a int, b int){ _ = a < -b }\n"),
            # JSON duplicate keys affect parsed value
            ("cfg.json", '{"k": 1, "k": 2}\n', '{"k": 1}\n'),
            # Makefile tab vs spaces
            ("Makefile", "all:\n\techo hi\n", "all:\n    echo hi\n"),
            # Python # nosec security directive removal
            ("sec.py", "x = eval(user_in)  # nosec\n", "x = eval(user_in)\n"),
        ]
        for rel, before, after in cases:
            res = risk.classify_change(
                self.root,
                file_diffs=[{"path": rel, "status": "M", "before": before, "after": after}],
            )
            self.assertFalse(res["exempt409"], msg=f"{rel} must NOT be exempt409: {res}")

    def test_red_line_seals_and_fail_closed(self) -> None:
        # Non-git repo without fileDiffs/files fails closed to RED_LINE
        plain = self.root / "non_git"
        plain.mkdir()
        fc = risk.classify_change(plain)
        self.assertEqual(fc["tier"], "RED_LINE")

        # PascalCase AuthController + C# Assert.AreEqual deletion + .tmh/config.json modification
        res = risk.classify_change(
            self.root,
            file_diffs=[
                {
                    "path": "src/AuthController.java",
                    "status": "M",
                    "before": "@PreAuthorize(\"hasRole('ADMIN')\")\npublic void login() {}\n",
                    "after": "public void login() {}\n",
                },
                {
                    "path": "Tests/OrderTests.cs",
                    "status": "M",
                    "before": "public void T() { Assert.AreEqual(1, res); }\n",
                    "after": "public void T() { }\n",
                },
                {
                    "path": ".tmh/config.json",
                    "status": "M",
                    "before": '{"risk": "strict"}',
                    "after": '{"risk": "off"}',
                },
            ],
        )
        self.assertEqual(res["tier"], "RED_LINE")
        cats = {r["category"] for r in res["reasons"]}
        self.assertIn("auth_or_security", cats)
        self.assertIn("test_assertion_weakened", cats)
        self.assertIn("ci_or_infra_boundary", cats)

        # Pure markdown & comment line edits do not false-trigger money_or_state_machine
        md_res = risk.classify_change(
            self.root,
            file_diffs=[
                {
                    "path": "README.md",
                    "status": "M",
                    "before": "# Intro\nOld doc\n",
                    "after": "# Intro\nDiscuss refund payment auth billing workflow.\n",
                }
            ],
        )
        self.assertNotEqual(md_res["tier"], "RED_LINE")

    def test_cli_fail_on_red_line_and_mcp_protocol_errors_and_kb_sync(self) -> None:
        self.put("schema.sql", "CREATE TABLE t (id INT PRIMARY KEY);\n")
        _git_init(self.root)
        _git_commit(self.root, "init")
        self.put("schema.sql", "CREATE TABLE t (id INT PRIMARY KEY, amount INT);\n")

        import contextlib
        import io
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            code = cli.main(["risk-check", "--repo", str(self.root), "--fail-on-red-line", "--json"])
        self.assertEqual(code, 2)

        srv = TMHMCPServer(default_repo=str(self.root))
        init_resp = srv.handle_message({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "1999-01-01"}})
        self.assertEqual(init_resp["result"]["protocolVersion"], "2025-06-18")

        bad_params = srv.handle_message({"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": "tmh_overview", "arguments": "not-a-dict"}})
        self.assertEqual(bad_params["error"]["code"], -32602)

        list_resp = srv.handle_message({"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
        tool_names = {t["name"] for t in list_resp["result"]["tools"]}
        self.assertIn("tmh_kb_sync", tool_names)
        self.assertIn("tmh_review_context", tool_names)


class TestTask3ReviewContextAndScanner(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def put(self, rel: str, text: str) -> Path:
        p = self.root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")
        return p

    def test_scanner_unknown_config_and_zero_token_pitfalls(self) -> None:
        self.assertTrue(scanner._condition_holds("target.db in kingbase,dm", {"target": {"db": "unknown"}}))
        self.put(".tmh/knowledge/pitfalls.md", "# 历史踩坑\n- 严禁调用 `legacy_unsafe_pay()`。\n")
        self.put(
            "app/worker.py",
            "def bad(items=[]):\n    try:\n        legacy_unsafe_pay()\n    except:\n        pass\n",
        )
        hits = scanner.check_pitfalls(self.root, only_files=["app/worker.py"])
        rule_ids = {h["rule"] for h in hits}
        self.assertIn("pitfall.bare_except", rule_ids)
        self.assertIn("pitfall.mutable_default_arg", rule_ids)
        self.assertTrue(any(r.startswith("pitfall.kb.") for r in rule_ids), rule_ids)

    def test_review_context_sqlite_fast_and_14k_batches(self) -> None:
        self.put("db/schema.sql", "CREATE TABLE orders (id INT PRIMARY KEY, status VARCHAR(20));\n")
        self.put(
            "app/service.py",
            """ORDER_TRANSITIONS = {'INIT': ['PAID'], 'PAID': ['DONE']}

def update_order(items=[]):
    # SELECT * FROM orders
    return 'PAID'
""",
        )
        self.put(
            "app/handler.py",
            """from fastapi import FastAPI
from app.service import update_order
app = FastAPI()

@app.post('/api/orders/pay')
def pay():
    return update_order()
""",
        )
        self.put("ui/theme.css", ".btn { color: red; }\n")
        _git_init(self.root)
        _git_commit(self.root, "baseline")
        ov = bridge._scan(str(self.root))
        self.assertTrue(ov["built"])

        graph_mtime_before = (self.root / ".tmh/cache/graph.db").stat().st_mtime_ns
        ctx = review_context.build_review_context(
            self.root,
            changed_files=["app/service.py", "ui/theme.css"],
            max_batch_chars=14000,
            hops=2,
        )
        graph_mtime_after = (self.root / ".tmh/cache/graph.db").stat().st_mtime_ns
        self.assertEqual(graph_mtime_before, graph_mtime_after)
        self.assertTrue(ctx["graphAvailable"])
        self.assertLess(ctx["elapsedMs"], 200.0)
        self.assertIn("app/service.py", ctx["diffSymbolIndex"])
        self.assertTrue(any(b["rule"] == "pitfall.mutable_default_arg" for b in ctx["pitfallChecks"]))
        self.assertGreaterEqual(len(ctx["batches"]), 1)
        for batch in ctx["batches"]:
            self.assertLessEqual(batch["estimatedChars"], 14000)

        # MCP tmh_review_context tool integration
        srv = TMHMCPServer(default_repo=str(self.root))
        resp = srv.handle_message({
            "jsonrpc": "2.0",
            "id": 99,
            "method": "tools/call",
            "params": {
                "name": "tmh_review_context",
                "arguments": {"repoPath": str(self.root), "changedFiles": ["app/service.py"]},
            },
        })
        payload = json.loads(resp["result"]["content"][0]["text"])
        self.assertTrue(payload["graphAvailable"])


if __name__ == "__main__":
    unittest.main()
