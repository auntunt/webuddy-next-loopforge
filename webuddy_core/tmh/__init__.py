"""TMH — Deterministic Code Graph, Living Knowledge Base & Evidence Engine.

Zero-dependency Python toolkit for legacy & enterprise codebase comprehension:
- Multi-language code graph (call chains, HTTP routes, DB tables/DDL, statecharts)
- Living project knowledge base with code-fingerprint staleness tracking
- Anti-hallucination source evidence verification & in-toto hash-chain packages
- Built-in CLI and zero-dependency stdio MCP server for AI coding agents
"""
from __future__ import annotations

import sys

# Service and CLI imports are read-only, including cold imports inside audited tools.
sys.dont_write_bytecode = True

__version__ = "0.4.0"
__all__ = ["__version__"]
