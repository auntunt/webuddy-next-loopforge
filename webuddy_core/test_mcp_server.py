import io
import json
import tempfile
import unittest
from pathlib import Path

from tmh.mcp_server import TMHMCPServer


class TestMCPServer(unittest.TestCase):
    def _send(self, server: TMHMCPServer, messages: list[dict | str]) -> list[dict]:
        raw_lines = [
            m if isinstance(m, str) else json.dumps(m, ensure_ascii=False)
            for m in messages
        ]
        in_stream = io.StringIO("\n".join(raw_lines) + "\n")
        out_stream = io.StringIO()
        code = server.serve(stdin=in_stream, stdout=out_stream)
        self.assertEqual(code, 0)
        return [json.loads(line) for line in out_stream.getvalue().splitlines() if line.strip()]

    def test_protocol_lifecycle_and_errors(self) -> None:
        server = TMHMCPServer()
        responses = self._send(
            server,
            [
                {
                    "jsonrpc": "2.0",
                    "id": 1,
                    "method": "initialize",
                    "params": {"protocolVersion": "2025-03-26"},
                },
                {"jsonrpc": "2.0", "method": "notifications/initialized"},
                {"jsonrpc": "2.0", "id": 2, "method": "ping"},
                {"jsonrpc": "2.0", "id": 3, "method": "tools/list"},
                {"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": {"name": "no_such_tool", "arguments": {}}},
                {"jsonrpc": "2.0", "id": 5, "method": "unknown/method"},
                "{not valid json",
            ],
        )

        # notifications/initialized produces no response -> 6 responses total
        self.assertEqual(len(responses), 6)

        init_res = responses[0]["result"]
        self.assertEqual(init_res["protocolVersion"], "2025-03-26")
        self.assertEqual(init_res["serverInfo"]["name"], "tmh")

        self.assertEqual(responses[1]["result"], {})

        tools = responses[2]["result"]["tools"]
        names = {t["name"] for t in tools}
        self.assertIn("tmh_scan", names)
        self.assertIn("tmh_impact", names)
        self.assertIn("tmh_verify_evidence", names)

        self.assertEqual(responses[3]["error"]["code"], -32602)
        self.assertEqual(responses[4]["error"]["code"], -32601)
        self.assertEqual(responses[5]["error"]["code"], -32700)

    def test_end_to_end_tool_calls_with_default_repo(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            repo = Path(td)
            (repo / "service.py").write_text(
                "def calculate_tax(amount: float) -> float:\n    return round(amount * 0.13, 2)\n",
                encoding="utf-8",
            )
            server = TMHMCPServer(default_repo=str(repo))
            responses = self._send(
                server,
                [
                    {
                        "jsonrpc": "2.0",
                        "id": 10,
                        "method": "tools/call",
                        "params": {"name": "tmh_scan", "arguments": {}},
                    },
                    {
                        "jsonrpc": "2.0",
                        "id": 11,
                        "method": "tools/call",
                        "params": {
                            "name": "tmh_verify_evidence",
                            "arguments": {"ref": "service.py:1-2"},
                        },
                    },
                    {
                        "jsonrpc": "2.0",
                        "id": 12,
                        "method": "tools/call",
                        "params": {
                            "name": "tmh_read",
                            "arguments": {"path": "builtin:db-dialects.md", "start": 1, "end": 5},
                        },
                    },
                    {
                        "jsonrpc": "2.0",
                        "id": 13,
                        "method": "tools/call",
                        "params": {
                            "name": "tmh_search",
                            "arguments": {"query": "calculate_tax"},
                        },
                    },
                    {
                        "jsonrpc": "2.0",
                        "id": 14,
                        "method": "tools/call",
                        "params": {"name": "tmh_kb_status", "arguments": {}},
                    },
                ],
            )
            self.assertEqual(len(responses), 5)
            for resp in responses:
                self.assertIn("result", resp, msg=f"unexpected error: {resp}")
                self.assertFalse(resp["result"]["isError"], msg=f"tool returned isError: {resp}")

            ev = json.loads(responses[1]["result"]["content"][0]["text"])
            self.assertTrue(ev["valid"])
            self.assertIn("calculate_tax", ev["snippet"])

            kb_doc = json.loads(responses[2]["result"]["content"][0]["text"])
            self.assertTrue(kb_doc["content"])

    def test_missing_repo_returns_tool_error(self) -> None:
        server = TMHMCPServer()
        responses = self._send(
            server,
            [
                {
                    "jsonrpc": "2.0",
                    "id": 20,
                    "method": "tools/call",
                    "params": {"name": "tmh_scan", "arguments": {}},
                }
            ],
        )
        self.assertTrue(responses[0]["result"]["isError"])


if __name__ == "__main__":
    unittest.main()
