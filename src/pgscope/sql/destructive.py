"""Find the statements a user would want to be asked about before they run.

This guards against a model's mistake, not against a hostile caller: DO blocks, function bodies and dynamic SQL are
not inspected. The security boundary is restricted mode and the privileges of the PostgreSQL role.
"""

from typing import Any

import pglast
from pglast.enums import AlterTableType
from pglast.visitors import Skip
from pglast.visitors import Visitor

_DROP_STATEMENTS = {
    "DropdbStmt": "DROP DATABASE",
    "DropRoleStmt": "DROP ROLE",
    "DropOwnedStmt": "DROP OWNED",
    "DropTableSpaceStmt": "DROP TABLESPACE",
    "DropSubscriptionStmt": "DROP SUBSCRIPTION",
    "DropUserMappingStmt": "DROP USER MAPPING",
    "TruncateStmt": "TRUNCATE",
}


class _Finder(Visitor):
    def __init__(self) -> None:
        super().__init__()
        self.reasons: list[str] = []

    def _add(self, reason: str) -> None:
        if reason not in self.reasons:
            self.reasons.append(reason)

    def visit(self, ancestors: Any, node: Any) -> Any:  # pyright: ignore[reportIncompatibleVariableOverride]
        name = type(node).__name__
        if name in _DROP_STATEMENTS:
            self._add(_DROP_STATEMENTS[name])
        elif name == "DropStmt":
            self._add("DROP " + node.removeType.name.removeprefix("OBJECT_").replace("_", " "))
        elif name in ("DeleteStmt", "UpdateStmt") and node.whereClause is None:
            self._add(f"{name.removesuffix('Stmt').upper()} without WHERE")
        elif name == "AlterTableCmd" and node.subtype == AlterTableType.AT_DropColumn:
            self._add("ALTER TABLE DROP COLUMN")
        elif name == "CreateFunctionStmt":
            return Skip  # a function body runs only when called, which is a declared limit
        elif name == "ExplainStmt" and not any(option.defname == "analyze" for option in node.options or ()):
            return Skip  # plain EXPLAIN only plans
        return None


def destructive_reasons(sql: str, *, first_statement_runs: bool = True) -> list[str]:
    """Reasons to confirm `sql`, in order of appearance; empty when there are none or the SQL does not parse.

    `first_statement_runs=False` is for a caller that only plans the first statement (EXPLAIN without ANALYZE):
    whatever follows a semicolon still executes.
    """
    try:
        statements = pglast.parse_sql(sql)
    except pglast.Error, ValueError:
        return []  # a syntax error, psql meta-command or unencodable text: the database decides
    finder = _Finder()
    for statement in statements if first_statement_runs else statements[1:]:
        finder(statement)
    return finder.reasons
