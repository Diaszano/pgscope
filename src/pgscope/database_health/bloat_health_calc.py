"""Report tables whose statistics show many dead tuples."""

from psycopg.errors import InsufficientPrivilege

from ..sql import SafeSqlDriver
from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import make_finding

# The text names the worst tables; the structured items carry up to MAX_ITEMS.
MAX_TEXT_TABLES = 20


class BloatHealthCalc:
    def __init__(self, sql_driver: SqlDriver, min_dead_tuples: int = 10_000, min_dead_percent: float = 20.0):
        self.sql_driver = sql_driver
        self.min_dead_tuples = min_dead_tuples
        self.min_dead_percent = min_dead_percent

    async def dead_tuples_check(self) -> HealthFinding:
        metrics = {"count": 0, "min_dead_tuples": self.min_dead_tuples, "min_dead_percent": self.min_dead_percent}
        try:
            rows = await SafeSqlDriver.execute_param_query(
                self.sql_driver,
                """
                SELECT schemaname AS schema, relname AS table,
                       n_dead_tup AS dead_tuples, n_live_tup AS live_tuples,
                       100.0 * n_dead_tup / NULLIF(n_live_tup + n_dead_tup, 0) AS dead_percent,
                       EXTRACT(EPOCH FROM now() - GREATEST(last_vacuum, last_autovacuum)) AS seconds_since_vacuum
                FROM pg_catalog.pg_stat_user_tables
                WHERE n_dead_tup >= {}
                  AND 100.0 * n_dead_tup / NULLIF(n_live_tup + n_dead_tup, 0) >= {}
                ORDER BY n_dead_tup DESC, schemaname, relname
            """,
                [self.min_dead_tuples, self.min_dead_percent],
            )
        except InsufficientPrivilege:
            return make_finding("bloat.dead_tuples", "unavailable", "pg_stat_user_tables could not be read by this role.", metrics=metrics)
        if not rows:
            return make_finding("bloat.dead_tuples", "ok", "No tables with significant dead tuples found.", metrics=metrics)

        tables = [r.cells for r in rows]
        lines = ["Tables with many dead tuples:"]
        for t in tables[:MAX_TEXT_TABLES]:
            since = t["seconds_since_vacuum"]
            vacuumed = "never vacuumed" if since is None else f"last vacuumed {float(since):.0f}s ago"
            lines.append(
                f"Table '{t['schema']}.{t['table']}' has {t['dead_tuples']:,} dead tuples ({float(t['dead_percent']):.1f}% of rows), {vacuumed}"
            )
        if len(tables) > MAX_TEXT_TABLES:
            lines.append(f"{len(tables) - MAX_TEXT_TABLES} more tables omitted.")
        lines.append("Counts are statistics estimates, not page measurements.")
        return make_finding(
            "bloat.dead_tuples",
            "warning",
            "\n".join(lines),
            metrics={**metrics, "count": len(tables)},
            items=[
                {key: t[key] for key in ("schema", "table", "dead_tuples", "live_tuples", "dead_percent", "seconds_since_vacuum")} for t in tables
            ],
        )
