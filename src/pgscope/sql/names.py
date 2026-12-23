"""Table and column names as SQL text, quoted only when PostgreSQL needs it."""

import re

from pglast import keywords

_PLAIN_NAME = re.compile(r"[a-z_][a-z0-9_$]*")
_KEYWORDS = keywords.RESERVED_KEYWORDS | keywords.COL_NAME_KEYWORDS | keywords.TYPE_FUNC_NAME_KEYWORDS


def _quoted(part: str) -> str:
    if _PLAIN_NAME.fullmatch(part) and part not in _KEYWORDS:
        return part
    return '"' + part.replace('"', '""') + '"'


def sql_name(*parts: str | None) -> str:
    """Join raw name parts, such as schema and table, into a name ready to use in SQL."""
    return ".".join(_quoted(part) for part in parts if part)


def raw_name(name: str) -> str:
    """Undo sql_name for a single part, to compare it with catalog columns."""
    return name[1:-1].replace('""', '"') if name.startswith('"') else name
