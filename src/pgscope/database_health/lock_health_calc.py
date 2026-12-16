"""Report blocked sessions in the current database."""

from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import make_finding


class LockHealthCalc:
    def __init__(self, sql_driver: SqlDriver):
        self.sql_driver = sql_driver

    async def lock_health_check(self) -> HealthFinding:
        rows = await self.sql_driver.execute_query("""
            SELECT a.pid AS waiting_pid, blocker.pid AS blocking_pid,
                   EXTRACT(EPOCH FROM now() - locks.waitstart) AS wait_seconds
            FROM pg_catalog.pg_stat_activity a
            CROSS JOIN LATERAL unnest(pg_catalog.pg_blocking_pids(a.pid)) AS blocker(pid)
            LEFT JOIN LATERAL (
                SELECT min((to_jsonb(l)->>'waitstart')::timestamptz) AS waitstart
                FROM pg_catalog.pg_locks l WHERE l.pid = a.pid AND NOT l.granted
            ) locks ON true
            WHERE a.datid = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database())
            ORDER BY locks.waitstart ASC NULLS LAST, a.pid, blocker.pid
            LIMIT 21
        """)
        if not rows:
            return make_finding("locks.blocking", "ok", "No blocking sessions found.", metrics={"count": 0})
        lines = [
            f"Waiting PID {r.cells['waiting_pid']} blocked by PID {r.cells['blocking_pid']} (wait {float(r.cells['wait_seconds']):.1f}s)"
            if r.cells["wait_seconds"] is not None
            else f"Waiting PID {r.cells['waiting_pid']} blocked by PID {r.cells['blocking_pid']} (wait duration unavailable)"
            for r in rows[:20]
        ]
        if len(rows) > 20:
            lines.append("Additional blocking pairs omitted.")
        return make_finding(
            "locks.blocking",
            "warning",
            "\n".join(lines),
            # LIMIT 21 only proves "more than 20": the real total is unknown when truncated.
            metrics={"count": None if len(rows) > 20 else len(rows)},
            items=[
                {"waiting_pid": r.cells["waiting_pid"], "blocking_pid": r.cells["blocking_pid"], "wait_seconds": r.cells["wait_seconds"]}
                for r in rows[:20]
            ],
            truncated=len(rows) > 20,
        )
