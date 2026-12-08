import io
import json
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

from tmh import cli


def _make_sample_repo(root: Path) -> None:
    (root / "schema.sql").write_text(
        """
CREATE TABLE orders (
    id INTEGER PRIMARY KEY,
    status VARCHAR(32) NOT NULL,
    amount NUMERIC(12, 2) NOT NULL
);
CREATE TABLE order_items (
    id INTEGER PRIMARY KEY,
    order_id INTEGER NOT NULL REFERENCES orders(id),
    sku VARCHAR(64) NOT NULL
);
""".strip()
        + "\n",
        encoding="utf-8",
    )
    (root / "app.py").write_text(
        """
from fastapi import FastAPI

app = FastAPI()


def validate_order(order_id: int) -> bool:
    return order_id > 0


def approve_order(order_id: int) -> str:
    if not validate_order(order_id):
        raise ValueError("invalid order")
    # UPDATE orders SET status = 'APPROVED' WHERE id = ?
    return "APPROVED"


@app.post("/api/orders/{order_id}/approve")
def http_approve_order(order_id: int) -> dict:
    status = approve_order(order_id)
    return {"order_id": order_id, "status": status}
""".strip()
        + "\n",
        encoding="utf-8",
    )
    (root / ".env").write_text("API_SECRET=super-secret-value\n", encoding="utf-8")


def _run_cli(*args: str, stdin_text: str = "") -> tuple[int, str, str]:
    out_buf = io.StringIO()
    err_buf = io.StringIO()
    old_stdin = cli.sys.stdin
    try:
        cli.sys.stdin = io.StringIO(stdin_text)
        with redirect_stdout(out_buf), redirect_stderr(err_buf):
            code = cli.main(list(args))
    finally:
        cli.sys.stdin = old_stdin
    return code, out_buf.getvalue(), err_buf.getvalue()


class TestCLI(unittest.TestCase):
    def test_scan_overview_search_read_impact_chain_and_evidence(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            _make_sample_repo(repo)

            code, out, err = _run_cli("scan", "--repo", str(repo))
            self.assertEqual(code, 0, msg=err)
            scan_res = json.loads(out)
            self.assertTrue((repo / ".tmh" / "cache" / "graph.db").is_file())
            self.assertTrue(scan_res.get("built"))
            self.assertGreaterEqual(scan_res["scanStats"]["nodes"], 5)
            self.assertEqual(scan_res["tableCount"], 2)

            code, out, err = _run_cli("overview", "--repo", str(repo))
            self.assertEqual(code, 0, msg=err)
            ov = json.loads(out)
            self.assertGreaterEqual(len(ov.get("builtinDocs") or []), 6)

            code, out, err = _run_cli("search", "--repo", str(repo), "--query", "orders")
            self.assertEqual(code, 0, msg=err)
            search_res = json.loads(out)
            self.assertIn("hits", search_res)
            self.assertTrue(len(search_res["hits"]) > 0)

            # Read built-in domain KB
            code, out, err = _run_cli("read", "--path", "builtin:crypto-sm.md", "--start", "1", "--end", "10")
            self.assertEqual(code, 0, msg=err)
            kb_res = json.loads(out)
            self.assertIn("content", kb_res)
            self.assertTrue(len(kb_res["content"]) > 0)

            # Secret files must be blocked
            code, _out, err = _run_cli("read", "--repo", str(repo), "--path", ".env")
            self.assertNotEqual(code, 0)
            self.assertIn("error", err)

            # Anti-hallucination evidence check
            code, out, err = _run_cli("verify-evidence", "--repo", str(repo), "--ref", "app.py:10-15")
            self.assertEqual(code, 0, msg=err)
            ev_res = json.loads(out)
            self.assertTrue(ev_res.get("valid"))
            self.assertIn("approve_order", ev_res.get("snippet", ""))

            # Impact & chain & statecharts & kb-status
            for cmd in (
                ("impact", "--repo", str(repo), "--target", "approve_order"),
                ("chain", "--repo", str(repo), "--query", "order approve"),
                ("statecharts", "--repo", str(repo)),
                ("kb-status", "--repo", str(repo)),
                ("questions", "--repo", str(repo)),
            ):
                code, out, err = _run_cli(*cmd)
                self.assertEqual(code, 0, msg=f"{cmd} failed: {err}")
                self.assertIsInstance(json.loads(out), dict)

            # Ask & answer open question
            code, out, err = _run_cli("ask", "--repo", str(repo), "--question", "Can approved orders be canceled?")
            self.assertEqual(code, 0, msg=err)
            asked = json.loads(out)
            self.assertTrue(asked.get("ok"))

            code, out, err = _run_cli("answer", "--repo", str(repo), "--num", "1", "--text", "Only by finance admin.")
            self.assertEqual(code, 0, msg=err)
            self.assertTrue(json.loads(out).get("ok"))

    def test_evidence_cli_roundtrip(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            log_path = Path(td) / "evidence.jsonl"
            stmt_path = Path(td) / "statement.json"

            code, out, err = _run_cli(
                "evidence-append",
                "--log",
                str(log_path),
                "--kind",
                "review",
                "--by",
                "alice",
                "--data",
                '{"verdict":"pass"}',
            )
            self.assertEqual(code, 0, msg=err)
            rec1 = json.loads(out)["record"]

            code, out, err = _run_cli(
                "evidence-export",
                "--log",
                str(log_path),
                "--name",
                "PR-101",
                "--summary",
                '{"status":"approved"}',
                "--out",
                str(stmt_path),
            )
            self.assertEqual(code, 0, msg=err)
            self.assertTrue(stmt_path.is_file())

            code, out, err = _run_cli(
                "evidence-verify",
                "--statement",
                str(stmt_path),
                "--anchor",
                rec1["hash"],
            )
            self.assertEqual(code, 0, msg=err)
            verify_res = json.loads(out)
            self.assertTrue(verify_res["ok"])
            self.assertEqual(verify_res["verdict"], "anchored")


if __name__ == "__main__":
    unittest.main()
