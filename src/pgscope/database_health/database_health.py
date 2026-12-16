from __future__ import annotations

import logging
from enum import StrEnum

import mcp.types as types

from ..security.errors import PublicToolError
from .bloat_health_calc import BloatHealthCalc
from .buffer_health_calc import BufferHealthCalc
from .checkpoint_health_calc import CheckpointHealthCalc
from .connection_health_calc import ConnectionHealthCalc
from .constraint_health_calc import ConstraintHealthCalc
from .database_activity_calc import DatabaseActivityCalc
from .findings import HealthFinding
from .findings import HealthReport
from .findings import build_report
from .index_health_calc import IndexHealthCalc
from .lock_health_calc import LockHealthCalc
from .replication_calc import ReplicationCalc
from .sequence_health_calc import SequenceHealthCalc
from .transaction_health_calc import TransactionHealthCalc
from .vacuum_health_calc import VacuumHealthCalc

ResponseType = list[types.TextContent | types.ImageContent | types.EmbeddedResource]

logger = logging.getLogger(__name__)


class HealthType(StrEnum):
    INDEX = "index"
    CONNECTION = "connection"
    VACUUM = "vacuum"
    SEQUENCE = "sequence"
    REPLICATION = "replication"
    BUFFER = "buffer"
    CONSTRAINT = "constraint"
    LOCKS = "locks"
    TRANSACTIONS = "transactions"
    BLOAT = "bloat"
    DATABASE = "database"
    CHECKPOINT = "checkpoint"
    ALL = "all"


class DatabaseHealthTool:
    """Tool for analyzing database health metrics."""

    def __init__(self, sql_driver):
        self.sql_driver = sql_driver

    async def _database_name(self) -> str:
        rows = await self.sql_driver.execute_query("SELECT current_database() AS current_database")
        return str(rows[0].cells["current_database"]) if rows else "unknown"

    async def health(self, health_type: str) -> HealthReport:
        """Run database health checks for the specified components.

        Args:
            health_type: Comma-separated list of health check types to perform (see HealthType)

        Returns:
            The typed report; `to_text()` renders the text sent to clients
        """
        try:
            health_types = {HealthType(x.strip()) for x in health_type.split(",")}
        except ValueError:
            raise PublicToolError(
                "INVALID_HEALTH_TYPE",
                (
                    f"Invalid health types provided: '{health_type}'. "
                    + f"Valid values are: {', '.join(sorted([t.value for t in HealthType]))}. "
                    + "Please try again with a comma-separated list of valid health types."
                ),
            ) from None

        if HealthType.ALL in health_types:
            health_types = {t for t in HealthType if t != HealthType.ALL}

        # pg_stat_activity and replication views span the whole instance; everything else is per database.
        database = await self._database_name()
        findings: list[HealthFinding] = []

        if HealthType.INDEX in health_types:
            index_health = IndexHealthCalc(self.sql_driver)
            findings.append(await index_health.invalid_index_check())
            findings.append(await index_health.duplicate_index_check())
            findings.append(await index_health.index_bloat())
            findings.append(await index_health.unused_indexes())

        if HealthType.CONNECTION in health_types:
            findings.append(await ConnectionHealthCalc(self.sql_driver).connection_health_check())

        if HealthType.VACUUM in health_types:
            findings.append(await VacuumHealthCalc(self.sql_driver).transaction_id_danger_check())

        if HealthType.SEQUENCE in health_types:
            findings.append(await SequenceHealthCalc(self.sql_driver).sequence_danger_check())

        if HealthType.REPLICATION in health_types:
            findings.append(await ReplicationCalc(self.sql_driver).replication_health_check())

        if HealthType.BUFFER in health_types:
            buffer_health = BufferHealthCalc(self.sql_driver)
            findings.append(await buffer_health.index_hit_rate())
            findings.append(await buffer_health.table_hit_rate())

        if HealthType.LOCKS in health_types:
            findings.append(await LockHealthCalc(self.sql_driver).lock_health_check())

        if HealthType.CONSTRAINT in health_types:
            findings.append(await ConstraintHealthCalc(self.sql_driver).invalid_constraints_check())

        if HealthType.TRANSACTIONS in health_types:
            transaction_health = TransactionHealthCalc(self.sql_driver)
            findings.append(await transaction_health.long_running_check())
            findings.append(await transaction_health.xmin_holders_check())

        if HealthType.BLOAT in health_types:
            findings.append(await BloatHealthCalc(self.sql_driver).dead_tuples_check())

        if HealthType.DATABASE in health_types:
            findings.append(await DatabaseActivityCalc(self.sql_driver).activity_check())

        if HealthType.CHECKPOINT in health_types:
            findings.append(await CheckpointHealthCalc(self.sql_driver).pressure_check())

        return build_report(database, findings)
