"""Recognize the statements PostgreSQL refuses to run inside a transaction block."""

import pglast
from pglast import ast
from pglast.enums import ReindexObjectType

_ALWAYS = (ast.CreatedbStmt, ast.DropdbStmt, ast.AlterSystemStmt, ast.CreateTableSpaceStmt, ast.DropTableSpaceStmt)
_MULTI_TABLE_REINDEX = (
    ReindexObjectType.REINDEX_OBJECT_SCHEMA,
    ReindexObjectType.REINDEX_OBJECT_SYSTEM,
    ReindexObjectType.REINDEX_OBJECT_DATABASE,
)


def requires_autocommit(sql: str) -> bool:
    """Whether `sql` is exactly one statement that must run outside a transaction; False when it does not parse."""
    try:
        statements = pglast.parse_sql(sql)
    except pglast.Error, ValueError:
        return False  # the database reports the error
    if len(statements) != 1:
        return False
    node = statements[0].stmt
    if isinstance(node, ast.VacuumStmt):
        return bool(node.is_vacuumcmd)
    if isinstance(node, (ast.IndexStmt, ast.DropStmt)):
        return bool(node.concurrent)
    if isinstance(node, ast.ReindexStmt):
        return node.kind in _MULTI_TABLE_REINDEX or any(param.defname == "concurrently" for param in node.params or ())
    return isinstance(node, _ALWAYS)
