#!/usr/bin/env python3
"""Tests for Universal KB Fallback (non-code doc folders & partial code projects)."""
import tempfile
import unittest
from pathlib import Path
import sys

BASE = Path(__file__).resolve().parent
if str(BASE) not in sys.path:
    sys.path.insert(0, str(BASE))

try:
    from tmh import bridge
except ImportError:
    import bridge


class TestUniversalKBFallback(unittest.TestCase):
    def test_pure_chinese_docs_folder_fallback(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "需求文档").mkdir()
            (root / "运维手册").mkdir()
            (root / "需求文档" / "登录方案.md").write_text(
                "# 登录与权限设计\n\n## 单点登录流程\n用户通过企业 SSO 登录后获取短期会话凭证。\n",
                encoding="utf-8",
            )
            (root / "运维手册" / "发布规范.txt").write_text(
                "每周二和周四下午四点执行灰度发布，发布前需核验健康探针。\n",
                encoding="utf-8",
            )
            (root / ".env").write_text("SECRET_KEY=super-secret-value\n", encoding="utf-8")

            ov = bridge._scan(str(root))
            self.assertTrue(ov["built"])
            self.assertEqual(ov["kbMode"], "doc_fallback")
            self.assertGreaterEqual(len(ov["domains"]), 2)
            self.assertGreaterEqual(ov["pageCount"], 2)

            # Verify Chinese folders did not collide into a single "root" page
            titles = [d["title"] for d in ov["domains"]]
            self.assertTrue(any("需求文档" in t for t in titles), f"missing 需求文档 in {titles}")
            self.assertTrue(any("运维手册" in t for t in titles), f"missing 运维手册 in {titles}")

            # Verify fallback full-text search hits Chinese text with file:line and never leaks .env
            sr = bridge._search(str(root), "灰度发布", 10)
            self.assertTrue(any("发布规范.txt" in (h.get("path") or "") for h in sr["hits"]), sr)
            sr_secret = bridge._search(str(root), "super-secret-value", 10)
            self.assertEqual(len(sr_secret["hits"]), 0)

    def test_partial_code_folder_fallback(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "utils").mkdir()
            (root / "utils" / "calc.py").write_text(
                "# 简易税率计算工具\ndef calc_tax(amount: float) -> float:\n    return round(amount * 0.06, 2)\n",
                encoding="utf-8",
            )
            ov = bridge._scan(str(root))
            self.assertTrue(ov["built"])
            self.assertEqual(ov["kbMode"], "partial_fallback")
            self.assertGreaterEqual(len(ov["domains"]), 1)
            self.assertGreaterEqual(ov["pageCount"], 1)

            sr = bridge._search(str(root), "calc_tax", 10)
            self.assertTrue(any("utils/calc.py" in (h.get("path") or "") for h in sr["hits"]), sr)


if __name__ == "__main__":
    unittest.main()
