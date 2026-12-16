"""Report how often checkpoints are forced by WAL volume instead of the timer."""

from psycopg.errors import InsufficientPrivilege

from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import make_finding


class CheckpointHealthCalc:
    def __init__(self, sql_driver: SqlDriver, min_checkpoints: int = 10, requested_warning_percent: float = 50.0):
        self.sql_driver = sql_driver
        self.min_checkpoints = min_checkpoints
        self.requested_warning_percent = requested_warning_percent

    async def pressure_check(self) -> HealthFinding:
        try:
            version_rows = await self.sql_driver.execute_query("SELECT current_setting('server_version_num')::int AS version")
            # PostgreSQL 17 moved the checkpoint counters out of pg_stat_bgwriter.
            if version_rows and version_rows[0].cells["version"] >= 170000:
                query = """
                    SELECT num_timed AS timed, num_requested AS requested, stats_reset,
                           EXTRACT(EPOCH FROM now() - stats_reset) AS seconds_since_reset
                    FROM pg_catalog.pg_stat_checkpointer
                """
            else:
                query = """
                    SELECT checkpoints_timed AS timed, checkpoints_req AS requested, stats_reset,
                           EXTRACT(EPOCH FROM now() - stats_reset) AS seconds_since_reset
                    FROM pg_catalog.pg_stat_bgwriter
                """
            rows = await self.sql_driver.execute_query(query)
        except InsufficientPrivilege:
            rows = None
        if not rows:
            return make_finding("checkpoint.pressure", "unavailable", "Checkpoint statistics could not be read by this role.")

        c = rows[0].cells
        total = c["timed"] + c["requested"]
        requested_percent = 100 * c["requested"] / total if total else None
        reset = c["stats_reset"].isoformat() if c["stats_reset"] else None
        high = requested_percent is not None and total >= self.min_checkpoints and requested_percent >= self.requested_warning_percent

        share = "" if requested_percent is None else f" ({requested_percent:.1f}% requested)"
        summary = f"Checkpoints: {c['timed']} timed, {c['requested']} requested{share} since {reset or 'statistics were created (never reset)'}."
        if high:
            summary += " Checkpoints are often forced by WAL volume; consider raising max_wal_size."
        return make_finding(
            "checkpoint.pressure",
            "warning" if high else "ok",
            summary,
            metrics={
                "timed": c["timed"],
                "requested": c["requested"],
                "requested_percent": requested_percent,
                "stats_reset": reset,
                "seconds_since_reset": c["seconds_since_reset"],
                "min_checkpoints": self.min_checkpoints,
                "requested_warning_percent": self.requested_warning_percent,
            },
        )
