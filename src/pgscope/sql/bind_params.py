# --- Parameter replacement ---

import logging
import math
import re
from typing import Any
from typing import cast

from pglast import parse_sql
from pglast.ast import A_Expr
from pglast.ast import ColumnRef
from pglast.ast import Node
from pglast.ast import ParamRef
from pglast.ast import RangeVar
from pglast.ast import SelectStmt
from pglast.ast import TypeCast
from pglast.enums import A_Expr_Kind
from pglast.parser import ParseError
from pglast.parser import scan
from pglast.visitors import Skip
from pglast.visitors import Visitor

from ..security.errors import PublicToolError
from ..security.errors import log_public_error
from .names import raw_name
from .names import sql_name
from .safe_sql import SafeSqlDriver
from .sql_driver import SqlDriver

logger = logging.getLogger(__name__)

_NUMERIC_TYPES = {"smallint", "integer", "bigint", "numeric", "decimal", "real", "double precision"}

# Parameters whose value depends only on the keyword before them
_KEYWORD_VALUES = {"LIMIT": "100", "OFFSET": "0", "INTERVAL": "'2 days'"}


def find_parameters(query: str) -> list[tuple[int, int, str]]:
    """Start, end and previous token of each real parameter: "$1" inside a string, a quoted name or a comment is only text."""
    parameters = []
    previous = ""
    for token in scan(query):
        if token.name == "PARAM":
            parameters.append((token.start, token.end + 1, previous))
        if not token.name.endswith("COMMENT"):
            previous = token.name
    return parameters


def _insert_literals(query: str, literals: list[tuple[int, int, str]]) -> str:
    """Put each literal in its position, and refuse a text that is no longer the same statements."""
    result = query
    for start, end, literal in reversed(literals):
        result = result[:start] + literal + result[end:]
    try:
        same = len(parse_sql(result)) == len(parse_sql(query))
    except ParseError as e:
        raise PublicToolError("SQL_VALIDATION_FAILED", "The SQL statement could not be parsed.") from e
    if not same:
        raise PublicToolError("SQL_VALIDATION_FAILED", "The SQL statement changed when its parameters were replaced.")
    return result


def sql_literal(value: Any) -> str:
    """Write a value as a SQL constant that stays closed whatever the value holds."""
    if isinstance(value, bool):
        return str(value).lower()
    if isinstance(value, int) or (isinstance(value, float) and math.isfinite(value)):
        return str(value)
    text = str(value).replace("'", "''")
    # E'' reads the backslash the same way whatever standard_conforming_strings says.
    return "E'" + text.replace("\\", "\\\\") + "'" if "\\" in text else f"'{text}'"


# --- Visitor Classes ---

# How a parameter is compared, by kind of expression; the plain operators keep their own text
_COMPARISONS = {
    A_Expr_Kind.AEXPR_IN: "=",
    A_Expr_Kind.AEXPR_LIKE: "like",
    A_Expr_Kind.AEXPR_ILIKE: "like",
    A_Expr_Kind.AEXPR_OP_ANY: "any",
    A_Expr_Kind.AEXPR_OP_ALL: "any",
}
_BETWEEN = {A_Expr_Kind.AEXPR_BETWEEN, A_Expr_Kind.AEXPR_NOT_BETWEEN, A_Expr_Kind.AEXPR_BETWEEN_SYM, A_Expr_Kind.AEXPR_NOT_BETWEEN_SYM}


def _parameter_number(node: Any) -> int | None:
    """Number of a parameter, with or without casts."""
    while isinstance(node, TypeCast):
        node = node.arg
    return node.number if isinstance(node, ParamRef) else None


def cte_references(statement: Any) -> set[int]:
    """Return the id() of each RangeVar that names a CTE in scope instead of a table."""
    refs: set[int] = set()
    todo: list[tuple[Any, frozenset[str]]] = [(statement, frozenset())]
    while todo:
        node, visible = todo.pop()
        if isinstance(node, tuple):
            todo += [(item, visible) for item in node]
        elif isinstance(node, RangeVar):
            if node.schemaname is None and node.relname in visible:
                refs.add(id(node))
        elif isinstance(node, Node):
            with_clause: Any = getattr(node, "withClause", None)
            if with_clause:
                if with_clause.recursive:
                    visible |= {cte.ctename for cte in with_clause.ctes}
                for cte in with_clause.ctes:
                    todo.append((cte.ctequery, visible))
                    visible |= {cte.ctename}
            todo += [(getattr(node, member), visible) for member in node if member != "withClause"]
    return refs


class TableAliasVisitor(Visitor):
    """Extracts tables, as SQL names, and the aliases that point to them."""

    def __init__(self, cte_refs: set[int] | None = None) -> None:
        super().__init__()  # Initialize the base Visitor class
        self.cte_refs = cte_refs or set()
        self.aliases: dict[str, str] = {}
        self.tables: set[str] = set()

    def __call__(self, node):
        super().__call__(node)
        return self.aliases, self.tables

    def visit_RangeVar(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """Visit table references, including those in FROM clause."""
        if isinstance(node, RangeVar):  # Type narrowing for RangeVar
            if node.relname is None or id(node) in self.cte_refs:
                return
            table = sql_name(node.schemaname, node.relname)
            self.tables.add(table)
            self.aliases[(node.alias and node.alias.aliasname) or node.relname] = table


class ColumnCollector(Visitor):
    """
    Collects the columns of the WHERE, JOIN, ORDER BY, HAVING and SELECT clauses.

    A SELECT alias is seen only by a bare ORDER BY name, as in PostgreSQL. A bare GROUP BY name can be one too, but the
    aliased expression is already collected from the SELECT clause.
    """

    clauses = frozenset({"targetList", "fromClause", "whereClause", "havingClause", "sortClause"})

    def __init__(self) -> None:
        super().__init__()
        self.context_stack = []  # Stack of (tables, aliases) for each scope
        self.columns = {}  # Collected columns, keyed by table
        self.parameters: dict[int, tuple[list[str], str, str]] = {}  # number -> tables, column and comparison
        self.collecting = False  # True inside one of the clauses above
        self.cte_refs: set[int] | None = None

    def __call__(self, node):
        if self.cte_refs is None:  # the first call gets the whole statement; the nested ones get parts of it
            self.cte_refs = cte_references(node)
        super().__call__(node)
        return self.columns

    def _scope(self, *nodes: Any) -> tuple[set[str], dict[str, str]]:
        """Tables and aliases the nodes bring into scope."""
        visitor = TableAliasVisitor(self.cte_refs)
        for node in nodes:
            visitor(node)
        return visitor.tables, visitor.aliases

    def _tables_of(self, fields: list[str]) -> set[str]:
        """Tables a column reference may belong to; empty for CTEs, subquery aliases and unknown names.

        A column without prefix goes to every table in scope: the catalog later drops the tables that do not have it.
        """
        if len(fields) == 1:
            return self.context_stack[-1][0]
        for tables, aliases in reversed(self.context_stack):
            if len(fields) == 3 and sql_name(*fields[:2]) in tables:
                return {sql_name(*fields[:2])}
            if fields[-2] in aliases:
                return {aliases[fields[-2]]}
        return set()

    def visit_SelectStmt(self, ancestors: list[Node], node: SelectStmt) -> Any:  # noqa: N802
        """Visit each clause once, with the tables of this SELECT in scope."""
        outer = self.collecting
        self.context_stack.append(self._scope(*(node.fromClause or ())))
        for member in node:
            clause = getattr(node, member)
            if member == "sortClause" and clause:
                clause = self._sort_keys(clause, node.targetList or ())
            if isinstance(clause, (tuple, Node)):
                self.collecting = member in self.clauses
                self(clause)
        self.context_stack.pop()
        self.collecting = outer
        return Skip  # the clauses were visited above

    def _sort_keys(self, sort_clause: Any, target_list: Any) -> tuple[Any, ...]:
        """ORDER BY expressions; a bare name that is a SELECT alias becomes the aliased expression."""
        aliases = {target.name: target.val for target in target_list if target.name}
        return tuple(
            aliases.get(getattr(item.node.fields[0], "sval", None), item.node)
            if isinstance(item.node, ColumnRef) and item.node.fields and len(item.node.fields) == 1
            else item.node
            for item in sort_clause
        )

    def visit_ColumnRef(self, ancestors: list[Node], node: ColumnRef) -> None:  # noqa: N802
        """Collect a column name."""
        fields: list[str] = [getattr(field, "sval", "*") for field in node.fields or ()]
        if self.collecting and self.context_stack and fields and fields[-1] != "*":
            for table in self._tables_of(fields):
                self.columns.setdefault(table, set()).add(sql_name(fields[-1]))

    def visit_A_Expr(self, ancestors: list[Node], node: A_Expr) -> None:  # noqa: N802
        """Record the parameters compared directly with a column."""
        column, value, kind = node.lexpr, node.rexpr, cast(A_Expr_Kind, node.kind)
        operator = getattr(node.name[-1], "sval", "") if node.name else ""
        if kind == A_Expr_Kind.AEXPR_OP:
            if operator not in ("=", "<>", "<", ">", "<=", ">="):
                return
            comparison = operator
            if not isinstance(column, ColumnRef):
                column, value = value, column
        elif kind in _BETWEEN:
            comparison = "between"
        elif kind in _COMPARISONS:
            comparison = _COMPARISONS[kind]
        else:
            return
        if not isinstance(column, ColumnRef) or not self.context_stack:
            return
        fields = [getattr(field, "sval", "*") for field in column.fields or ()]
        for position, item in enumerate(value if isinstance(value, tuple) else (value,)):
            number = _parameter_number(item)
            if number is not None:
                bound = ("lower", "upper")[position] if comparison == "between" else comparison
                self.parameters.setdefault(number, (sorted(self._tables_of(fields)), sql_name(fields[-1]), bound))


class SqlBindParams:
    """
    Replaces parameter placeholders with appropriate values based on column statistics.
    """

    def __init__(self, sql_driver: SqlDriver):
        self.sql_driver = sql_driver
        self._column_stats_cache = {}

    async def replace_parameters(self, query: str) -> str:
        """Replace parameter placeholders with appropriate values based on column statistics.

        This handles queries from pg_stat_statements where literals
        have been replaced with $1, $2, etc.
        """
        try:
            parameters = find_parameters(query)
            if not parameters:
                logger.debug("No bind parameters found in query")
                return query

            statement = parse_sql(query)[0].stmt
            if not isinstance(statement, SelectStmt) or not self.extract_columns(query):
                return self._replace_parameters_generic(query)
            collector = ColumnCollector()
            collector(statement)

            literals = []
            for start, end, previous in parameters:
                if previous in _KEYWORD_VALUES:
                    literals.append((start, end, _KEYWORD_VALUES[previous]))
                    continue

                tables, column, comparison = collector.parameters.get(int(query[start + 1 : end]), ([], "", ""))
                stats = await self._first_column_statistics(tables, column)
                if stats:
                    literals.append((start, end, self._get_literal(stats, comparison)))
                    continue

                # Extract a narrower context
                clause_starts = [m.start() for m in re.finditer(r"\s(?:where|and|or)\s|[,(]", query[:start], re.IGNORECASE)]
                clause_start = clause_starts[-1] if clause_starts else max(0, start - 100)
                literals.append((start, end, self._get_generic_replacement(query[clause_start:end])))

            return _insert_literals(query, literals)
        except PublicToolError:
            raise
        except ParseError as e:
            raise PublicToolError("SQL_VALIDATION_FAILED", "The SQL statement could not be parsed.") from e
        except Exception as e:
            raise ValueError("Error replacing parameters") from e

    def _get_literal(self, stats: dict[str, Any], comparison: str) -> str:
        """Write a sampled value the way the comparison needs it."""
        if comparison in ("lower", "upper"):
            bound = self._get_bound_values(stats, is_lower=comparison == "lower")
            return sql_literal(bound if stats.get("data_type", "").lower() in _NUMERIC_TYPES else str(bound))
        if comparison == "any":
            element = str(self._get_sample_value(stats, "=")).replace("\\", "\\\\").replace('"', '\\"')
            return sql_literal(f'{{"{element}"}}')
        return self._get_replacement_value(stats, comparison)

    def _get_bound_values(self, stats: dict[str, Any], is_lower: bool = True) -> Any:
        """Get appropriate bound values for range queries based on column statistics.

        Args:
            stats: Column statistics from pg_stats
            is_lower: True if we want the lower bound, False for upper bound

        Returns:
            Appropriate tight bound value based on available statistics, raw: sql_literal turns it into SQL
        """
        data_type = stats.get("data_type", "").lower()

        # First check for most common values - these are statistically most relevant
        common_vals = stats.get("common_vals")
        common_freqs = stats.get("common_freqs")

        if common_vals and common_freqs and len(common_vals) == len(common_freqs):
            # Use the most common value if available
            if len(common_vals) > 0:
                common_vals_list = list(common_vals)  # make sure it's a list
                common_freqs_list = list(common_freqs)  # make sure it's a list
                # Find the most frequent value
                max_freq_idx = common_freqs_list.index(max(common_freqs_list))
                most_common = common_vals_list[max_freq_idx]

                # For tight bounds, use the most common value with small adjustment
                try:
                    if isinstance(most_common, float):
                        # Small +/- adjustment around most common value
                        adjustment = abs(most_common) * 0.05 if most_common != 0 else 1
                        return most_common - adjustment if is_lower else most_common + adjustment
                    if isinstance(most_common, int):
                        # Small +/- adjustment around most common value
                        adjustment = abs(most_common) * 0.05 if most_common != 0 else 1
                        return int(most_common - adjustment) if is_lower else int(most_common + adjustment)
                    elif isinstance(most_common, str) and most_common.isdigit():
                        # For string digits, convert and adjust
                        num_val = float(most_common)
                        adjustment = abs(num_val) * 0.05 if num_val != 0 else 1
                        return str(int(num_val - adjustment)) if is_lower else str(int(num_val + adjustment))
                    else:
                        # For non-numeric, just use most common
                        return most_common
                except TypeError, ValueError:
                    logger.warning("Error adapting most common value")
                    # If adaptation fails, just use the value
                    return most_common

        # Next, try histogram bounds focusing on central values
        histogram_bounds = stats.get("histogram_bounds")
        if histogram_bounds and len(histogram_bounds) >= 3:
            # For tight bounds, use values very close to median
            median_idx = len(histogram_bounds) // 2
            # Only move 10% away from median in either direction for tight bounds
            idx_offset = max(1, len(histogram_bounds) // 10)

            if is_lower:
                bound_idx = max(0, median_idx - idx_offset)
            else:
                bound_idx = min(len(histogram_bounds) - 1, median_idx + idx_offset)

            return histogram_bounds[bound_idx]

        # Fall back to standard statistics if available
        most_common = stats.get("most_common_vals", [None])[0] if stats.get("most_common_vals") else None
        if most_common is not None:
            return most_common

        # Use very conservative defaults as last resort
        if data_type in ["smallint", "integer", "bigint"]:
            return 10 if is_lower else 20  # Very tight range
        elif data_type in ["numeric", "decimal", "real", "double precision", "float"]:
            return 10.0 if is_lower else 20.0  # Very tight range
        elif "date" in data_type or "time" in data_type:
            return "2023-01-01" if is_lower else "2023-01-31"  # Just one month
        elif data_type == "boolean":
            return "true"  # Same value for both bounds for boolean
        else:
            # Default string-like behavior - narrow range
            return "m" if is_lower else "n"  # Just two adjacent letters

    async def _first_column_statistics(self, tables: list[str], column_name: str) -> dict[str, Any] | None:
        """Statistics from the first table that really has the column."""
        for table in tables:
            stats = await self._get_column_statistics(table, column_name)
            if stats:
                return stats
        return None

    async def _get_column_statistics(self, table_name: str, column_name: str) -> dict[str, Any] | None:
        """Get the type of a column, plus its statistics when it has them. Both names are SQL names."""
        # Create a cache key from table and column name
        cache_key = f"{table_name}.{column_name}"

        # Check if we already have this in cache
        if cache_key in self._column_stats_cache:
            return self._column_stats_cache[cache_key]

        # Not in cache, query the database
        try:
            query = """
            SELECT
                c.data_type,
                s.most_common_vals as common_vals,
                s.most_common_freqs as common_freqs,
                s.histogram_bounds,
                s.null_frac,
                s.n_distinct,
                s.correlation
            FROM pg_class t
            JOIN pg_namespace n ON n.oid = t.relnamespace
            JOIN information_schema.columns c ON c.table_schema = n.nspname AND c.table_name = t.relname
            LEFT JOIN pg_stats s ON s.schemaname = n.nspname AND s.tablename = t.relname AND s.attname = c.column_name
            WHERE t.oid = to_regclass({})
            AND c.column_name = {}
            """

            result = await SafeSqlDriver.execute_param_query(
                self.sql_driver,
                query,
                [table_name, raw_name(column_name)],
            )
            if not result or not result[0]:
                self._column_stats_cache[cache_key] = None
                return None

            stats = dict(result[0].cells)

            # Convert PostgreSQL arrays to Python lists for easier handling
            for key in ["common_vals", "common_freqs", "histogram_bounds"]:
                if key in stats and stats[key] is not None:
                    if isinstance(stats[key], str):
                        # Parse array literals like '{val1,val2}' into Python lists
                        array_str = stats[key].strip("{}")
                        if array_str:
                            stats[key] = [self._parse_pg_array_value(val) for val in array_str.split(",")]
                        else:
                            stats[key] = []

            # Cache the processed results
            self._column_stats_cache[cache_key] = stats
            return stats
        except Exception as e:
            log_public_error(logger, "get_column_statistics", e, level=logging.WARNING)
            self._column_stats_cache[cache_key] = None
            return None

    def _parse_pg_array_value(self, value: str) -> Any:
        """Parse a single value from a PostgreSQL array representation."""
        value = value.strip()

        # Try to convert to appropriate type
        if value == "null":
            return None
        elif value.startswith('"') and value.endswith('"'):
            return value[1:-1]  # Strip quotes for string values

        # Try numeric conversion
        try:
            if "." in value:
                return float(value)
            else:
                return int(value)
        except ValueError:
            # Return as string if not a number
            return value

    def _get_replacement_value(self, stats: dict[str, Any], context: str) -> str:
        """Generate an appropriate replacement value based on column statistics."""
        return sql_literal(self._get_sample_value(stats, context))

    def _get_sample_value(self, stats: dict[str, Any], context: str) -> Any:
        """Choose a value the column accepts, before it is written as SQL."""
        data_type = stats.get("data_type", "").lower()
        common_vals = stats.get("common_vals")
        histogram_bounds = stats.get("histogram_bounds")

        # If we have common values, use the most common one for equality,
        # or a value in the middle of the range for range queries

        # Detect query operator context
        is_equality = "=" in context and "!=" not in context and "<>" not in context
        is_range = any(op in context.lower() for op in [">", "<", ">=", "<=", "between"])
        is_like = "like" in context.lower()

        # For string types
        if "char" in data_type or data_type == "text":
            if is_like:
                return "%test%"
            elif common_vals:
                return str(common_vals[0])
            else:
                # Default string
                return "sample_value"

        # For numeric types
        elif data_type in _NUMERIC_TYPES:
            if histogram_bounds and is_range:
                # For range queries, use a value in the middle
                bounds = histogram_bounds
                if isinstance(bounds, list) and len(bounds) > 1:
                    middle_idx = len(bounds) // 2
                    value = bounds[middle_idx]
                    return value
            elif common_vals and is_equality:
                # Use most common value for equality
                return common_vals[0]
            elif histogram_bounds:
                # Use a reasonable value from histogram
                bounds = histogram_bounds
                if isinstance(bounds, list) and len(bounds) > 0:
                    return bounds[0]

            # Default numeric values by type
            if "int" in data_type:
                return 41
            else:
                return 41.5

        # For date/time types
        elif data_type == "date" or data_type.startswith("timestamp"):
            if is_range:
                return "2023-01-15"  # Middle of the month
            return "2023-01-01"

        # For boolean
        elif data_type == "boolean":
            return True

        # Any other type: a value the column really holds is valid whatever the type is
        if common_vals:
            return str(common_vals[0])
        if histogram_bounds:
            return str(histogram_bounds[len(histogram_bounds) // 2])
        if data_type == "uuid":
            return "00000000-0000-0000-0000-000000000000"
        return "sample_value"

    def _get_generic_replacement(self, context: str) -> str:
        """Provide a generic replacement when we can't determine the specific column type."""
        context = context.lower()

        # Try to guess based on context
        if any(date_word in context.split() for date_word in ["date", "timestamp", "time"]):
            return "'2023-01-01'"

        if any(word in context for word in ["id", "key", "code", "num"]):
            return "43"

        if "like" in context:
            return "'%sample%'"

        if any(word in context for word in ["amount", "price", "cost", "fee"]):
            return "99.99"

        # If in comparison context, use a number
        if any(op in context for op in ["=", ">", "<", ">=", "<="]):
            return "44"

        # Default to string
        return "'sample_value'"

    def _replace_parameters_generic(self, query: str) -> str:
        """Fallback generic parameter replacement when catalog lookup fails."""
        literals = []
        for start, end, previous in find_parameters(query):
            literals.append((start, end, _KEYWORD_VALUES.get(previous) or self._guess_literal(query[:start], query[end:])))
        return _insert_literals(query, literals)

    def _guess_literal(self, before: str, after: str) -> str:
        """Guess a value from the text around a parameter."""
        if re.search(r"like\s+$", before, re.IGNORECASE):
            return "'%'"
        if compared := re.search(r"(\w+)\s*[=<>]\s*$", before):
            return self._guess_literal_by_name(compared[1].lower())
        if re.search(r"between\s+$", before, re.IGNORECASE):
            return "10"
        if re.search(r"\d+ and $", before, re.IGNORECASE):
            return "100"
        if re.match(r" and \d+", after, re.IGNORECASE):
            return "1"
        if operator := re.search(r"[=<>]\s*$", before):
            return {"=": "45", "<": "100", ">": "1"}[operator[0].strip()]
        return "'sample_value'"

    def _guess_literal_by_name(self, col_name: str) -> str:
        """Guess a value from the name of the column."""
        # ID-like columns (numeric)
        if col_name.endswith("id"):
            return "46"

        # Date/time columns
        if any(word in col_name for word in ["date", "time", "created", "updated"]):
            return "'2023-01-01'"

        # Numeric-looking columns
        if any(word in col_name for word in ["amount", "price", "cost", "count", "num", "qty"]):
            return "46.5"

        # Status-like columns (likely string enums)
        if "status" in col_name or "type" in col_name or "state" in col_name:
            return "'active'"

        # Default to string for other columns
        return "'sample_value'"

    def extract_columns(self, query: str) -> dict[str, set[str]]:
        """Extract columns from a query using improved visitors."""
        try:
            parsed = parse_sql(query)
            if not parsed:
                return {}
            stmt = parsed[0].stmt
            if not isinstance(stmt, SelectStmt):
                return {}

            return self.extract_stmt_columns(stmt)

        except Exception as e:
            log_public_error(logger, "extract_columns_from_query", e, level=logging.WARNING)
            return {}

    def extract_stmt_columns(self, stmt: SelectStmt) -> dict[str, set[str]]:
        """Extract columns from a query using improved visitors."""
        try:
            # Second pass: collect columns with table context
            collector = ColumnCollector()
            collector(stmt)

            return collector.columns

        except Exception as e:
            log_public_error(logger, "extract_columns_from_statement", e, level=logging.WARNING)
            return {}
