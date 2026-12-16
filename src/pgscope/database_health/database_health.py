from __future__ import annotations

import logging
from enum import StrEnum

import mcp.types as types

from ..security.errors import PublicToolError
from .buffer_health_calc import BufferHealthCalc
from .connection_health_calc import ConnectionHealthCalc
from .constraint_health_calc import ConstraintHealthCalc
from .index_health_calc import IndexHealthCalc
from .lock_health_calc import LockHealthCalc
from .replication_calc import ReplicationCalc
from .sequence_health_calc import SequenceHealthCalc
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
    ALL = "all"


class DatabaseHealthTool:
    """Tool for analyzing database health metrics."""

    def __init__(self, sql_driver):
        self.sql_driver = sql_driver

    async def _database_name(self) -> str:
        rows = await self.sql_driver.execute_query("SELECT current_database() AS current_database")
        return str(rows[0].cells["current_database"]) if rows else "unknown"

    async def health(self, health_type: str) -> str:
        """Run database health checks for the specified components.

        Args:
            health_type: Comma-separated list of health check types to perform
                         Valid values: index, connection, vacuum, sequence, replication, buffer, constraint, all

        Returns:
            A string with the health check results
        """
        try:
            result = ""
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
                health_types = [t.value for t in HealthType if t != HealthType.ALL]

            # pg_stat_activity and replication views span the whole instance; everything else is per database.
            db_scope = f"[database-scoped: {await self._database_name()}] "
            instance_scope = "[instance-wide] "

            if HealthType.INDEX in health_types:
                index_health = IndexHealthCalc(self.sql_driver)
                result += "Invalid index check: " + db_scope + (await index_health.invalid_index_check()).summary + "\n"
                result += "Duplicate index check: " + db_scope + (await index_health.duplicate_index_check()).summary + "\n"
                result += "Index bloat: " + db_scope + (await index_health.index_bloat()).summary + "\n"
                result += "Unused index check: " + db_scope + (await index_health.unused_indexes()).summary + "\n"

            if HealthType.CONNECTION in health_types:
                connection_health = ConnectionHealthCalc(self.sql_driver)
                result += "Connection health: " + instance_scope + (await connection_health.connection_health_check()).summary + "\n"

            if HealthType.VACUUM in health_types:
                vacuum_health = VacuumHealthCalc(self.sql_driver)
                result += "Vacuum health: " + db_scope + (await vacuum_health.transaction_id_danger_check()).summary + "\n"

            if HealthType.SEQUENCE in health_types:
                sequence_health = SequenceHealthCalc(self.sql_driver)
                result += "Sequence health: " + db_scope + (await sequence_health.sequence_danger_check()).summary + "\n"

            if HealthType.REPLICATION in health_types:
                replication_health = ReplicationCalc(self.sql_driver)
                result += "Replication health: " + instance_scope + (await replication_health.replication_health_check()).summary + "\n"

            if HealthType.BUFFER in health_types:
                buffer_health = BufferHealthCalc(self.sql_driver)
                result += "Buffer health for indexes: " + db_scope + (await buffer_health.index_hit_rate()).summary + "\n"
                result += "Buffer health for tables: " + db_scope + (await buffer_health.table_hit_rate()).summary + "\n"

            if HealthType.LOCKS in health_types:
                result += "Lock health: " + db_scope + (await LockHealthCalc(self.sql_driver).lock_health_check()).summary + "\n"

            if HealthType.CONSTRAINT in health_types:
                constraint_health = ConstraintHealthCalc(self.sql_driver)
                result += "Constraint health: " + db_scope + (await constraint_health.invalid_constraints_check()).summary + "\n"

            return result if result else "No health checks were performed."
        except Exception:
            raise
