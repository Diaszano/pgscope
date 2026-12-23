# --- Parameter replacement ---

import logging
import math
import re
from typing import Any

from pglast import parse_sql
from pglast.ast import A_Expr
from pglast.ast import ColumnRef
from pglast.ast import JoinExpr
from pglast.ast import Node
from pglast.ast import RangeVar
from pglast.ast import SelectStmt
from pglast.ast import SortBy
from pglast.ast import SortGroupClause
from pglast.visitors import Visitor

from ..security.errors import log_public_error
from .names import raw_name
from .names import sql_name
from .safe_sql import SafeSqlDriver
from .sql_driver import SqlDriver

logger = logging.getLogger(__name__)

_IDENTIFIER = r'(?:\w+|"(?:[^"]|"")+")'
_NUMERIC_TYPES = {"smallint", "integer", "bigint", "numeric", "decimal", "real", "double precision"}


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


def cte_references(node: Any, visible: frozenset[str] = frozenset()) -> set[int]:
    """Return the id() of each RangeVar that names a CTE in scope instead of a table."""
    if isinstance(node, tuple):
        return {ref for item in node for ref in cte_references(item, visible)}
    if not isinstance(node, Node):
        return set()
    if isinstance(node, RangeVar):
        return {id(node)} if node.schemaname is None and node.relname in visible else set()
    refs: set[int] = set()
    with_clause: Any = getattr(node, "withClause", None)
    if with_clause:
        if with_clause.recursive:
            visible |= {cte.ctename for cte in with_clause.ctes}
        for cte in with_clause.ctes:
            refs |= cte_references(cte.ctequery, visible)
            visible |= {cte.ctename}
    for member in node:
        if member != "withClause":
            refs |= cte_references(getattr(node, member), visible)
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

    def visit_JoinExpr(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """Visit both sides of JOIN expressions."""
        if isinstance(node, JoinExpr):  # Type narrowing for JoinExpr
            if node.larg is not None:
                self(node.larg)  # type: ignore
            if node.rarg is not None:
                self(node.rarg)  # type: ignore


class ColumnCollector(Visitor):
    """
    Collects columns used in WHERE, JOIN, ORDER BY, GROUP BY, HAVING, and SELECT clauses.
    With improved handling of column aliases.
    """

    def __init__(self) -> None:
        super().__init__()
        self.context_stack = []  # Stack of (tables, aliases) for each scope
        self.columns = {}  # Collected columns, keyed by table
        self.target_list = None
        self.inside_select = False
        self.column_aliases = {}  # Track column aliases and their definitions
        self.current_query_level = 0  # Track nesting level for subqueries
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

    def visit_SelectStmt(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """Visit a SelectStmt node and process its targetList for column aliases."""
        if isinstance(node, SelectStmt):
            self.inside_select = True
            self.current_query_level += 1
            query_level = self.current_query_level

            # Push new context for this scope
            self.context_stack.append(self._scope(*(node.fromClause or ())))

            # First pass: collect column aliases from targetList
            if hasattr(node, "targetList") and node.targetList:
                self.target_list = node.targetList
                for target_entry in self.target_list:
                    if hasattr(target_entry, "name") and target_entry.name:
                        # This is a column alias
                        col_alias = target_entry.name
                        # Store the expression node for this alias
                        if hasattr(target_entry, "val"):
                            self.column_aliases[col_alias] = {
                                "node": target_entry.val,
                                "level": query_level,
                            }

            # Second pass: process the rest of the query
            self._process_query_clauses(node)

            # Pop context after processing
            self.context_stack.pop()
            self.inside_select = False
            self.current_query_level -= 1

    def _process_query_clauses(self, node):
        """Process various query clauses for column collection."""
        # Process targetList expressions
        if hasattr(node, "targetList") and node.targetList:
            self.target_list = node.targetList
            for target_entry in self.target_list:
                if hasattr(target_entry, "val"):
                    self(target_entry.val)

        # Handle GROUP BY clause
        if hasattr(node, "groupClause") and node.groupClause:
            for group_item in node.groupClause:
                if isinstance(group_item, SortGroupClause) and isinstance(group_item.tleSortGroupRef, int):
                    ref_index = group_item.tleSortGroupRef
                    if self.target_list and ref_index <= len(self.target_list):
                        target_entry = self.target_list[ref_index - 1]  # 1-based index
                        if hasattr(target_entry, "val"):
                            self(target_entry.val)
                        if hasattr(target_entry, "expr"):
                            self(target_entry.expr)  # Visit the expression

        # Process WHERE clause (including subqueries)
        if hasattr(node, "whereClause") and node.whereClause:
            self(node.whereClause)

        # Process FROM clause (may contain subqueries)
        if hasattr(node, "fromClause") and node.fromClause:
            for from_item in node.fromClause:
                self(from_item)

        # Process HAVING clause
        if hasattr(node, "havingClause") and node.havingClause:
            self(node.havingClause)

        # Handle ORDER BY clause
        if hasattr(node, "sortClause") and node.sortClause:
            for sort_item in node.sortClause:
                self._process_sort_item(sort_item)

    def _process_sort_item(self, sort_item):
        """Process a sort item, resolving column aliases if needed."""
        if not hasattr(sort_item, "node"):
            return

        # If it's a simple column reference, it might be an alias
        if isinstance(sort_item.node, ColumnRef) and hasattr(sort_item.node, "fields") and sort_item.node.fields:
            fields = [f.sval for f in sort_item.node.fields if hasattr(f, "sval")]
            if len(fields) == 1:
                col_name = fields[0]
                # Check if this is a known alias
                if col_name in self.column_aliases:
                    # Process the original expression instead
                    alias_info = self.column_aliases[col_name]
                    if alias_info["level"] == self.current_query_level:
                        self(alias_info["node"])
                        return

        # Regular processing for non-alias sort items
        self(sort_item.node)

    def visit_ColumnRef(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """Visit a ColumnRef node and collect column names, skipping aliases."""
        if isinstance(node, ColumnRef) and self.inside_select:
            if not hasattr(node, "fields") or not node.fields:
                return

            fields = [f.sval if hasattr(f, "sval") else "*" for f in node.fields]

            # Skip collecting if this is a reference to a column alias
            if len(fields) == 1 and (fields[0] == "*" or fields[0] in self.column_aliases):
                return

            if fields[-1] == "*" or not self.context_stack:
                return

            for table in self._tables_of(fields):
                self.columns.setdefault(table, set()).add(sql_name(fields[-1]))

    def visit_A_Expr(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """
        Visit an A_Expr node (arithmetic or comparison expression).
        """
        if isinstance(node, A_Expr) and self.inside_select:
            # Process left expression
            if hasattr(node, "lexpr") and node.lexpr:
                self(node.lexpr)
                if isinstance(node.lexpr, SelectStmt):
                    self.context_stack.append(self._scope(node.lexpr))
                    self(node.lexpr)
                    self.context_stack.pop()

            # Process right expression
            if hasattr(node, "rexpr") and node.rexpr:
                if isinstance(node.rexpr, SelectStmt):
                    self.context_stack.append(self._scope(node.rexpr))
                    self(node.rexpr)
                    self.context_stack.pop()
                else:
                    self(node.rexpr)

            # Special handling for IN clauses with subqueries
            if hasattr(node, "kind") and node.kind == 0:  # 0 is the kind for IN operator
                if hasattr(node, "rexpr") and node.rexpr and isinstance(node.rexpr, SelectStmt):
                    # Process the subquery in the IN clause
                    self.context_stack.append(self._scope(node.rexpr))
                    self(node.rexpr)
                    self.context_stack.pop()

    def visit_JoinExpr(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """
        Visit a JoinExpr node to handle JOIN conditions.
        """
        if isinstance(node, JoinExpr) and self.inside_select:  # Type narrowing for JoinExpr
            if hasattr(node, "larg") and node.larg:
                self(node.larg)
            if hasattr(node, "rarg") and node.rarg:
                self(node.rarg)
            if hasattr(node, "quals") and node.quals:
                self(node.quals)

    def visit_SortBy(self, ancestors: list[Node], node: Node) -> None:  # noqa: N802
        """
        Visit a SortBy node (ORDER BY expression).
        """
        if isinstance(node, SortBy) and self.inside_select:  # Type narrowing for SortBy
            if hasattr(node, "node") and node.node:
                self(node.node)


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
            modified_query = query
            # Find all parameter placeholders
            param_matches = list(re.finditer(r"\$\d+", query))
            if not param_matches:
                logger.debug("No bind parameters found in query")
                return query

            # Handle common special cases in a specific order to prevent incorrect replacements

            # 1. Handle LIMIT clauses - these should always be replaced with integers
            limit_pattern = re.compile(r"limit\s+\$(\d+)", re.IGNORECASE)
            modified_query = limit_pattern.sub(r"limit 100", modified_query)

            # 2. Handle static INTERVAL expressions
            interval_pattern = re.compile(r"interval\s+'(\d+)\s+([a-z]+)'", re.IGNORECASE)
            modified_query = interval_pattern.sub(lambda m: f"interval '2 {m.group(2)}'", modified_query)

            # 3. Handle parameterized INTERVAL expressions (INTERVAL $1)
            param_interval_pattern = re.compile(r"interval\s+\$(\d+)", re.IGNORECASE)
            modified_query = param_interval_pattern.sub("interval '2 days'", modified_query)

            # 4. Handle OFFSET clauses - similar to LIMIT
            offset_pattern = re.compile(r"offset\s+\$(\d+)", re.IGNORECASE)
            modified_query = offset_pattern.sub(r"offset 0", modified_query)

            # Find all remaining parameter placeholders
            param_matches = list(re.finditer(r"\$(\d+)", modified_query))
            if not param_matches:
                return modified_query

            table_columns = self.extract_columns(query)
            # Parameter number -> literal. Kept apart from the query text, so a "$1" inside a sampled value is never replaced.
            bounds: dict[str, str] = {}

            # Then, handle BETWEEN clauses as special cases
            between_pattern = re.compile(rf"((?:{_IDENTIFIER}\.)*{_IDENTIFIER})\s+between\s+\$(\d+)\s+and\s+\$(\d+)", re.IGNORECASE)
            for match in between_pattern.finditer(query):
                column_ref, param1, param2 = match.groups()
                # As PostgreSQL does, fold only the names without quotes
                parts = [raw_name(part) if part.startswith('"') else part.lower() for part in re.findall(_IDENTIFIER, column_ref)]
                col_name = sql_name(parts[-1])
                tables = [tbl for tbl, cols in table_columns.items() if col_name in cols]
                if len(parts) > 1:
                    # Resolve the table alias
                    tables = [tbl for tbl in tables if parts[-2] in self._get_table_aliases(query, tbl)]

                # Default numeric bounds if statistics not available
                lower_bound = 10
                upper_bound = 100
                stats = await self._first_column_statistics(tables, col_name)
                if stats:
                    # Get appropriate values for both bounds
                    lower_bound = self._get_bound_values(stats, is_lower=True)
                    upper_bound = self._get_bound_values(stats, is_lower=False)
                    if stats.get("data_type", "").lower() not in _NUMERIC_TYPES:
                        lower_bound, upper_bound = str(lower_bound), str(upper_bound)

                bounds[param1] = sql_literal(lower_bound)
                bounds[param2] = sql_literal(upper_bound)

            if not table_columns:
                return self._replace_parameters_generic(re.sub(r"\$(\d+)", lambda m: bounds.get(m[1], m[0]), modified_query))

            # Process each parameter from the last to the first, so earlier positions stay valid
            for match in reversed(param_matches):
                param_position = match.start()
                if match[1] in bounds:
                    modified_query = modified_query[:param_position] + bounds[match[1]] + modified_query[match.end() :]
                    continue

                # Extract a narrower context
                clause_starts = [m.start() for m in re.finditer(r"\s(?:where|and|or)\s|[,(]", modified_query[:param_position], re.IGNORECASE)]
                clause_start = clause_starts[-1] if clause_starts else max(0, param_position - 100)

                preceding_text = modified_query[clause_start : param_position + 2]

                # Try to identify which column this parameter belongs to
                column_info = self._identify_parameter_column(preceding_text, table_columns)
                if column_info:
                    table_name, column_name = column_info
                    others = [tbl for tbl, cols in table_columns.items() if tbl != table_name and column_name in cols]
                    stats = await self._first_column_statistics([table_name, *others], column_name)
                    if stats:
                        replacement = self._get_replacement_value(stats, preceding_text)
                    else:
                        replacement = self._get_generic_replacement(preceding_text)
                else:
                    replacement = self._get_generic_replacement(preceding_text)

                modified_query = modified_query[: match.start()] + replacement + modified_query[match.end() :]

            return modified_query
        except Exception as e:
            raise ValueError("Error replacing parameters") from e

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

    def _get_table_aliases(self, query: str, table_name: str) -> list[str]:
        """Extract table aliases for a given table using SQL parser.

        Args:
            query: The SQL query to parse
            table_name: The name of the table to find aliases for

        Returns:
            List of aliases (including the table name itself)
        """
        try:
            # Parse the query
            parsed = parse_sql(query)
            if not parsed:
                return [table_name]  # Return just the table name if parsing fails

            # Get the statement tree
            stmt = parsed[0].stmt
            assert stmt is not None

            # Use TableAliasVisitor to extract aliases
            alias_visitor = TableAliasVisitor()
            alias_visitor(stmt)

            # Find all aliases for this table
            aliases = [table_name]  # Always include the table name itself

            for alias, table in alias_visitor.aliases.items():
                if table == table_name:
                    aliases.append(alias)

            return aliases
        except Exception as e:
            log_public_error(logger, "extract_table_aliases", e)
            return [table_name]  # Fallback to just the table name

    def _identify_parameter_column(self, context: str, table_columns: dict[str, set[str]]) -> tuple[str, str] | None:
        """Identify which column a parameter likely belongs to based on context."""
        # Look for patterns like "column_name = $1" or "column_name IN ($1)"
        for table, columns in table_columns.items():
            for name in columns:
                # The query may quote a name that does not need it
                column = rf'(?<!\w)"?{re.escape(raw_name(name).replace('"', '""'))}"?'
                # Various patterns to match column references
                patterns = [
                    rf"{column}\s*=\s*\$\d+",  # column = $1
                    rf"{column}\s+in\s+\([^)]*\$\d+[^)]*\)",  # column in (...$1...)
                    rf"{column}\s+like\s+\$\d+",  # column like $1
                    rf"{column}\s*>\s*\$\d+",  # column > $1
                    rf"{column}\s*<\s*\$\d+",  # column < $1
                    rf"{column}\s*>=\s*\$\d+",  # column >= $1
                    rf"{column}\s*<=\s*\$\d+",  # column <= $1
                    rf"{column}\s+between\s+\$\d+\s+and\s+\$\d+",  # column between $1 and $2
                ]

                for pattern in patterns:
                    if re.search(pattern, context, re.IGNORECASE):
                        return (table, name)

        return None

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
                return "'%test%'"
            elif common_vals:
                return sql_literal(str(common_vals[0]))
            else:
                # Default string
                return "'sample_value'"

        # For numeric types
        elif data_type in _NUMERIC_TYPES:
            if histogram_bounds and is_range:
                # For range queries, use a value in the middle
                bounds = histogram_bounds
                if isinstance(bounds, list) and len(bounds) > 1:
                    middle_idx = len(bounds) // 2
                    value = bounds[middle_idx]
                    return sql_literal(value)
            elif common_vals and is_equality:
                # Use most common value for equality
                return sql_literal(common_vals[0])
            elif histogram_bounds:
                # Use a reasonable value from histogram
                bounds = histogram_bounds
                if isinstance(bounds, list) and len(bounds) > 0:
                    return sql_literal(bounds[0])

            # Default numeric values by type
            if "int" in data_type:
                return "41"
            else:
                return "41.5"

        # For date/time types
        elif data_type == "date" or data_type.startswith("timestamp"):
            if is_range:
                return "'2023-01-15'"  # Middle of the month
            return "'2023-01-01'"

        # For boolean
        elif data_type == "boolean":
            return "true"

        # Any other type: a value the column really holds is valid whatever the type is
        if common_vals:
            return sql_literal(str(common_vals[0]))
        if histogram_bounds:
            return sql_literal(str(histogram_bounds[len(histogram_bounds) // 2]))
        if data_type == "uuid":
            return "'00000000-0000-0000-0000-000000000000'"
        return "'sample_value'"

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
        try:
            modified_query = query

            # Replace string parameters
            modified_query = re.sub(r"(like) \$\d+", r"\1 '%'", modified_query, flags=re.IGNORECASE)

            # Context-aware replacements
            modified_query = re.sub(
                r"(\w+)\s*=\s*\$\d+",
                lambda m: self._context_replace(m, "="),
                modified_query,
            )
            modified_query = re.sub(
                r"(\w+)\s*<\s*\$\d+",
                lambda m: self._context_replace(m, "<"),
                modified_query,
            )
            modified_query = re.sub(
                r"(\w+)\s*>\s*\$\d+",
                lambda m: self._context_replace(m, ">"),
                modified_query,
            )

            # Replace numeric parameters in inequalities
            modified_query = re.sub(r"(\d+ and) \$\d+", r"\1 100", modified_query, flags=re.IGNORECASE)
            modified_query = re.sub(r"\$\d+ (and \d+)", r"1 \1", modified_query, flags=re.IGNORECASE)
            modified_query = re.sub(r">\s*\$\d+", "> 1", modified_query)
            modified_query = re.sub(r"<\s*\$\d+", "< 100", modified_query)
            modified_query = re.sub(r"=\s*\$\d+\b", "= 45", modified_query)

            # For any remaining parameters, use a generic replacement
            modified_query = re.sub(r"\$\d+", "'sample_value'", modified_query)

            return modified_query
        except Exception as e:
            log_public_error(logger, "replace_generic_parameters", e)
            return query

    def _context_replace(self, match, op: str):
        """Replace parameters based on column name context."""
        column = match.group(1)
        col_name = column.lower()

        # ID-like columns (numeric)
        if col_name.endswith("id") or col_name.endswith("_id") or col_name == "id":
            return f"{column} {op} 46"

        # Date/time columns
        if any(word in col_name for word in ["date", "time", "created", "updated"]):
            return f"{column} {op} '2023-01-01'"

        # Numeric-looking columns
        if any(word in col_name for word in ["amount", "price", "cost", "count", "num", "qty"]):
            return f"{column} {op} 46.5"

        # Status-like columns (likely string enums)
        if "status" in col_name or "type" in col_name or "state" in col_name:
            return f"{column} {op} 'active'"

        # Default to string for other columns
        return f"{column} {op} 'sample_value'"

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
