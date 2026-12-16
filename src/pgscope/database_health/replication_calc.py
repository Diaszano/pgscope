import asyncio
from dataclasses import dataclass

from psycopg.errors import InsufficientPrivilege

from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import Status
from .findings import make_finding


@dataclass
class ReplicationSlot:
    slot_name: str
    database: str
    active: bool


@dataclass
class ReplicationMetrics:
    is_replica: bool
    replication_lag_seconds: float | None
    is_replicating: bool
    replication_slots: list[ReplicationSlot]


class ReplicationCalc:
    def __init__(
        self,
        sql_driver: SqlDriver,
        lag_warning_seconds: float = 60,
        lag_critical_seconds: float = 600,
        lag_recheck_seconds: float = 1.0,
    ):
        self.sql_driver = sql_driver
        self.lag_recheck_seconds = lag_recheck_seconds
        self.lag_warning_seconds = lag_warning_seconds
        self.lag_critical_seconds = lag_critical_seconds
        self._server_version: int | None = None
        self._feature_support: dict[str, bool] = {}

    async def replication_health_check(self) -> HealthFinding:
        """Check replication health including lag and slots."""
        metrics = await self._get_replication_metrics()
        result = []
        streaming = False

        if metrics.is_replica:
            result.append("This is a replica database.")
            receiver = await self.sql_driver.execute_query("SELECT status FROM pg_stat_wal_receiver")
            streaming = bool(receiver)
            if receiver:
                result.append(f"WAL receiver status: {receiver[0].cells['status']}")
            else:
                result.append("No streaming WAL receiver; recovery may use archived WAL.")
            result.append("Has active downstream replicas." if metrics.is_replicating else "No downstream replicas connected.")

            # Check replication lag
            if metrics.replication_lag_seconds is not None:
                if metrics.replication_lag_seconds == 0:
                    result.append("No replication lag detected.")
                else:
                    result.append(f"Replication lag: {metrics.replication_lag_seconds:.1f} seconds")
        else:
            result.append("This is a primary database.")
            if metrics.is_replicating:
                result.append("Has active replicas connected.")
            else:
                result.append("No active replicas connected.")

        # Check replication slots for both primary and replica
        if metrics.replication_slots:
            active_slots = [s for s in metrics.replication_slots if s.active]
            inactive_slots = [s for s in metrics.replication_slots if not s.active]

            if active_slots:
                result.append("\nActive replication slots:")
                for slot in active_slots:
                    result.append(f"- {slot.slot_name} (database: {slot.database})")

            if inactive_slots:
                result.append("\nInactive replication slots:")
                for slot in inactive_slots:
                    result.append(f"- {slot.slot_name} (database: {slot.database})")
        else:
            result.append("\nNo replication slots found.")

        inactive = sum(1 for s in metrics.replication_slots if not s.active)
        # A swallowed InsufficientPrivilege marks the feature unsupported: the text reads "none", the status must not.
        # Without a streaming receiver the replay delay grows while the primary is idle, so it cannot judge health.
        lag = metrics.replication_lag_seconds if streaming else None
        confirmed = None
        if lag is not None and lag >= self.lag_warning_seconds:
            # The value is time since the last replayed commit: after an idle primary, one fresh commit looks like
            # a long lag until it is replayed. A second sample tells a standby that is behind from one catching up.
            await asyncio.sleep(self.lag_recheck_seconds)
            confirmed = await self._get_replication_lag()
            lag = min(lag, confirmed) if confirmed is not None else None
        status: Status
        if lag is not None and lag >= self.lag_critical_seconds:
            status = "critical"
        elif inactive or (lag is not None and lag >= self.lag_warning_seconds):
            status = "warning"
        else:
            status = "unavailable" if False in self._feature_support.values() else "ok"
        return make_finding(
            "replication.status",
            status,
            "\n".join(result),
            metrics={
                "is_replica": metrics.is_replica,
                "lag_seconds": metrics.replication_lag_seconds,
                "active_slots": len(metrics.replication_slots) - inactive,
                "inactive_slots": inactive,
                # False means the role may not read that view, so the value above is not an observation.
                "lag_visible": self._feature_supported("replication_lag"),
                "slots_visible": self._feature_supported("replication_slots"),
                "senders_visible": self._feature_supported("replicating"),
                "lag_warning_seconds": self.lag_warning_seconds,
                "lag_critical_seconds": self.lag_critical_seconds,
                "lag_confirmed_seconds": confirmed,
            },
            items=[{"slot_name": s.slot_name, "database": s.database, "active": s.active} for s in metrics.replication_slots],
        )

    async def _get_replication_metrics(self) -> ReplicationMetrics:
        """Get comprehensive replication metrics."""
        return ReplicationMetrics(
            is_replica=await self._is_replica(),
            replication_lag_seconds=await self._get_replication_lag(),
            is_replicating=await self._is_replicating(),
            replication_slots=await self._get_replication_slots(),
        )

    async def _is_replica(self) -> bool:
        """Check if this database is a replica."""
        result = await self.sql_driver.execute_query("SELECT pg_is_in_recovery()")
        result_list = [dict(x.cells) for x in result] if result is not None else []
        return bool(result_list[0]["pg_is_in_recovery"]) if result_list else False

    async def _get_replication_lag(self) -> float | None:
        """Get replication lag in seconds."""
        if not self._feature_supported("replication_lag"):
            return None

        # Use appropriate functions based on PostgreSQL version
        if await self._get_server_version() >= 100000:
            lag_condition = "pg_last_wal_receive_lsn() = pg_last_wal_replay_lsn()"
        else:
            lag_condition = "pg_last_xlog_receive_location() = pg_last_xlog_replay_location()"

        try:
            result = await self.sql_driver.execute_query(f"""
                SELECT
                    CASE
                        WHEN NOT pg_is_in_recovery() OR {lag_condition} THEN 0
                        ELSE EXTRACT (EPOCH FROM NOW() - pg_last_xact_replay_timestamp())
                    END
                AS replication_lag
            """)
            result_list = [dict(x.cells) for x in result] if result is not None else []
            lag = result_list[0]["replication_lag"] if result_list else None
            return float(lag) if lag is not None else None
        except InsufficientPrivilege:
            self._feature_support["replication_lag"] = False
            return None

    async def _get_replication_slots(self) -> list[ReplicationSlot]:
        """Get information about replication slots."""
        if await self._get_server_version() < 90400 or not self._feature_supported("replication_slots"):
            return []

        try:
            result = await self.sql_driver.execute_query("""
                SELECT
                    slot_name,
                    database,
                    active
                FROM pg_replication_slots
            """)
            if result is None:
                return []
            result_list = [dict(x.cells) for x in result]
            return [
                ReplicationSlot(
                    slot_name=row["slot_name"],
                    database=row["database"],
                    active=row["active"],
                )
                for row in result_list
            ]
        except InsufficientPrivilege:
            self._feature_support["replication_slots"] = False
            return []

    async def _is_replicating(self) -> bool:
        """Check if replication is active."""
        if not self._feature_supported("replicating"):
            return False

        try:
            result = await self.sql_driver.execute_query("SELECT state FROM pg_stat_replication")
            result_list = [dict(x.cells) for x in result] if result is not None else []
            return bool(result_list and len(result_list) > 0)
        except InsufficientPrivilege:
            self._feature_support["replicating"] = False
            return False

    async def _get_server_version(self) -> int:
        """Get PostgreSQL server version as a number (e.g. 100000 for version 10.0)."""
        if self._server_version is None:
            result = await self.sql_driver.execute_query("SHOW server_version_num")
            result_list = [dict(x.cells) for x in result] if result is not None else []
            self._server_version = int(result_list[0]["server_version_num"]) if result_list else 0
        return self._server_version

    def _feature_supported(self, feature: str) -> bool:
        """Check if a feature is supported and cache the result."""
        return self._feature_support.get(feature, True)
