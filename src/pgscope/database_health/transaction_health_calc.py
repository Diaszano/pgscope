"""Report long-running transactions and what else holds back the xmin horizon."""

from psycopg.errors import InsufficientPrivilege

from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import Status
from .findings import make_finding

MAX_SESSIONS = 20


class TransactionHealthCalc:
    def __init__(
        self,
        sql_driver: SqlDriver,
        warning_seconds: float = 300,
        critical_seconds: float = 3600,
        prepared_warning_seconds: float = 3600,
    ):
        self.sql_driver = sql_driver
        self.warning_seconds = warning_seconds
        self.critical_seconds = critical_seconds
        self.prepared_warning_seconds = prepared_warning_seconds

    async def long_running_check(self) -> HealthFinding:
        # Without pg_read_all_stats other users' sessions come back with NULL state and backend_type instead of an error.
        # Background workers (autovacuum) have no user and are not sessions, so they are left out of the hidden count.
        rows = await self.sql_driver.execute_query("""
            SELECT a.pid, a.state, a.usename, a.application_name,
                   EXTRACT(EPOCH FROM now() - a.xact_start) AS xact_seconds,
                   EXTRACT(EPOCH FROM now() - a.state_change) AS state_seconds,
                   (a.state IS NULL AND a.backend_type IS NULL AND a.usesysid IS NOT NULL) AS hidden
            FROM pg_catalog.pg_stat_activity a
            WHERE a.datname = current_database()
              AND a.pid <> pg_backend_pid()
              AND ((a.backend_type = 'client backend' AND a.xact_start IS NOT NULL)
                   OR (a.state IS NULL AND a.backend_type IS NULL AND a.usesysid IS NOT NULL))
            ORDER BY a.xact_start ASC NULLS LAST, a.pid
        """)
        sessions = [r.cells for r in rows or []]
        hidden = sum(1 for s in sessions if s["hidden"])
        visible = [s for s in sessions if not s["hidden"]]
        long_running = [s for s in visible if s["xact_seconds"] >= self.warning_seconds]
        oldest = max((s["xact_seconds"] for s in visible), default=None)

        lines: list[str] = []
        if long_running:
            lines.append("Long-running transactions found:")
            lines += [
                f"PID {s['pid']} ({s['state']}, user {s['usename']}) has had a transaction open for {float(s['xact_seconds']):.0f}s"
                for s in long_running[:MAX_SESSIONS]
            ]
            if len(long_running) > MAX_SESSIONS:
                lines.append("Additional transactions omitted.")
        if hidden:
            lines.append(f"{hidden} session{'s' if hidden != 1 else ''} could not be inspected (the role lacks pg_read_all_stats).")

        status: Status
        if oldest is not None and oldest >= self.critical_seconds:
            status = "critical"
        elif long_running:
            status = "warning"
        else:
            status = "unavailable" if hidden else "ok"

        return make_finding(
            "transactions.long_running",
            status,
            "\n".join(lines) or "No long-running transactions found.",
            metrics={
                "count": len(long_running),
                "oldest_seconds": oldest,
                "idle_in_transaction": sum(1 for s in visible if str(s["state"]).startswith("idle in transaction")),
                "hidden_sessions": hidden,
                "warning_seconds": self.warning_seconds,
                "critical_seconds": self.critical_seconds,
            },
            items=[
                {key: s[key] for key in ("pid", "state", "xact_seconds", "state_seconds", "usename", "application_name")}
                for s in long_running[:MAX_SESSIONS]
            ],
            truncated=len(long_running) > MAX_SESSIONS,
        )

    async def xmin_holders_check(self) -> HealthFinding:
        try:
            prepared = await self.sql_driver.execute_query("""
                -- xmin_age is the age of the prepared transaction's own xid, a lower bound on what it holds back
                SELECT gid, database, age(transaction) AS xmin_age,
                       EXTRACT(EPOCH FROM now() - prepared) AS age_seconds
                FROM pg_catalog.pg_prepared_xacts
                ORDER BY prepared, gid
            """)
        except InsufficientPrivilege:
            return make_finding("transactions.xmin_holders", "unavailable", "pg_prepared_xacts could not be read by this role.")
        try:
            slots = await self.sql_driver.execute_query("""
                SELECT slot_name, database, active, GREATEST(age(xmin), age(catalog_xmin)) AS xmin_age
                FROM pg_catalog.pg_replication_slots
                WHERE xmin IS NOT NULL OR catalog_xmin IS NOT NULL
                ORDER BY slot_name
            """)
        except InsufficientPrivilege:
            return make_finding("transactions.xmin_holders", "unavailable", "pg_replication_slots could not be read by this role.")

        items = []
        lines = []
        suspicious = False
        for r in prepared or []:
            p = r.cells
            items.append(
                {
                    "kind": "prepared",
                    "name": p["gid"],
                    "database": p["database"],
                    "xmin_age": p["xmin_age"],
                    "active": None,
                    "age_seconds": p["age_seconds"],
                }
            )
            lines.append(
                f"Prepared transaction '{p['gid']}' (database: {p['database']}) "
                f"has been open for {float(p['age_seconds']):.0f}s, xmin age {p['xmin_age']:,}"
            )
            suspicious = suspicious or p["age_seconds"] >= self.prepared_warning_seconds
        for r in slots or []:
            s = r.cells
            items.append(
                {
                    "kind": "slot",
                    "name": s["slot_name"],
                    "database": s["database"],
                    "xmin_age": s["xmin_age"],
                    "active": s["active"],
                    "age_seconds": None,
                }
            )
            state = "active" if s["active"] else "inactive"
            lines.append(f"Replication slot '{s['slot_name']}' (database: {s['database']}, {state}) holds xmin age {s['xmin_age']:,}")
            suspicious = suspicious or not s["active"]

        return make_finding(
            "transactions.xmin_holders",
            "warning" if suspicious else "ok",
            "\n".join(lines) or "No prepared transactions or replication slots are holding back xmin.",
            metrics={
                "prepared_count": len(prepared or []),
                "slot_count": len(slots or []),
                "oldest_xmin_age": max((i["xmin_age"] for i in items if i["xmin_age"] is not None), default=None),
            },
            items=items,
        )
