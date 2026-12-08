import tempfile
import unittest
from pathlib import Path

from tmh import evidence


class TestEvidenceChain(unittest.TestCase):
    def test_append_check_tamper_and_anchor(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            log = Path(td) / "ticket.jsonl"
            r1 = evidence.append(log, "static_scan", "ci", {"issues": 0})
            r2 = evidence.append(log, "human_signoff", "bob", {"approved": True})

            recs = evidence.read(log)
            ok, why = evidence.check(recs)
            self.assertTrue(ok, msg=why)
            self.assertEqual(evidence.head(recs), r2["hash"])

            stmt = evidence.statement("TICKET-42", recs, {"approved": True})
            verdict, _notes = evidence.verify_statement(stmt)
            self.assertEqual(verdict, "consistent")

            verdict, _notes = evidence.verify_statement(stmt, anchor=r1["hash"])
            self.assertEqual(verdict, "anchored")

            # Tamper with record payload -> must fail verification
            stmt["predicate"]["records"][0]["data"]["issues"] = 99
            verdict, _notes = evidence.verify_statement(stmt, anchor=r1["hash"])
            self.assertEqual(verdict, "bad")

    def test_legacy_webuddy_predicate_is_still_accepted(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            log = Path(td) / "legacy.jsonl"
            evidence.append(log, "review", "alice", {"ok": True})
            recs = evidence.read(log)
            stmt = evidence.statement("LEGACY-1", recs, {})
            stmt["predicateType"] = "https://webuddy.ai/evidence/v1"
            verdict, _notes = evidence.verify_statement(stmt)
            self.assertEqual(verdict, "consistent")

    def test_signed_statement_without_sign_module_gracefully_unverifiable(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            log = Path(td) / "signed.jsonl"
            evidence.append(log, "signoff", "alice", {"ok": True})
            recs = evidence.read(log)
            stmt = evidence.statement("SIGNED-1", recs, {})
            stmt["signature"] = {"alg": "ed25519", "sig": "deadbeef"}
            verdict, _notes = evidence.verify_statement(stmt)
            self.assertEqual(verdict, "consistent")
            verdict_strict, _notes = evidence.verify_statement(stmt, key="expected-fp")
            self.assertEqual(verdict_strict, "bad")


if __name__ == "__main__":
    unittest.main()
