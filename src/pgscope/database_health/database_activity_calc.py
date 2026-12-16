"""Report database-level counters: deadlocks, temp files, rollbacks and checksum failures."""

from psycopg.errors import InsufficientPrivilege

from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import Status
from .findings import make_finding


class DatabaseActivityCalc:
    def __init__(self, sql_driver: SqlDriver):
        self.sql_driver = sql_driver

    async def activity_check(self) -> HealthFinding:
        try:
            rows = await self.sql_driver.execute_query("""
                SELECT deadlocks, temp_files, temp_bytes, xact_commit, xact_rollback, conflicts,
                       checksum_failures, stats_reset,
                       EXTRACT(EPOCH FROM now() - stats_reset) AS seconds_since_reset
                FROM pg_catalog.pg_stat_database
                WHERE datname = current_database()
            """)
        except InsufficientPrivilege:
            rows = None
        if not rows:
            return make_finding("database.activity", "unavailable", "pg_stat_database could not be read for this database.")

        d = rows[0].cells
        transactions = d["xact_commit"] + d["xact_rollback"]
        rollback_percent = 100 * d["xact_rollback"] / transactions if transactions else None
        reset = d["stats_reset"].isoformat() if d["stats_reset"] else None
        failures = d["checksum_failures"]

        status: Status = "critical" if failures else "warning" if d["deadlocks"] else "ok"
        # The rollback rate never changes the status: restricted mode itself ends every query with ROLLBACK.
        rollbacks = (
            "no transactions recorded" if rollback_percent is None else f"{rollback_percent:.1f}% of {transactions:,} transactions rolled back"
        )
        summary = (
            f"{d['deadlocks']} deadlocks, {d['temp_files']} temp files ({d['temp_bytes']} bytes), "
            f"{rollbacks} since statistics were {f'last reset ({reset})' if reset else 'created (never reset)'}."
        )
        if failures:
            summary = f"Data checksum failures detected: {failures}. " + summary
        return make_finding(
            "database.activity",
            status,
            summary,
            metrics={
                "deadlocks": d["deadlocks"],
                "temp_files": d["temp_files"],
                "temp_bytes": d["temp_bytes"],
                "xact_commit": d["xact_commit"],
                "xact_rollback": d["xact_rollback"],
                "rollback_percent": rollback_percent,
                "conflicts": d["conflicts"],
                "checksum_failures": failures,
                "stats_reset": reset,
                "seconds_since_reset": d["seconds_since_reset"],
            },
        )
