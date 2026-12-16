from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import make_finding


class ConnectionHealthCalc:
    def __init__(
        self,
        sql_driver: SqlDriver,
        max_total_connections: int | None = None,
        max_idle_connections: int = 100,
    ):
        self.sql_driver = sql_driver
        self.max_total_connections = max_total_connections
        self.max_idle_connections = max_idle_connections

    async def total_connections_check(self) -> str:
        """Check if total number of connections is within healthy limits."""
        total = await self._get_total_connections()

        if self.max_total_connections is None or total <= self.max_total_connections:
            return f"Total connections healthy: {total}"
        return f"High number of connections: {total} (max: {self.max_total_connections})"

    async def idle_connections_check(self) -> str:
        """Check if number of idle connections is within healthy limits."""
        idle = await self._get_idle_connections()

        if idle <= self.max_idle_connections:
            return f"Idle connections healthy: {idle}"
        return f"High number of idle connections: {idle} (max: {self.max_idle_connections})"

    async def connection_health_check(self) -> HealthFinding:
        """Run all connection health checks and return combined results."""
        rows = await self.sql_driver.execute_query("""
            SELECT COUNT(*) FILTER (WHERE backend_type = 'client backend') AS total,
                   COUNT(*) FILTER (WHERE backend_type = 'client backend' AND state = 'idle in transaction') AS idle,
                   current_setting('max_connections')::int - current_setting('superuser_reserved_connections')::int
                     - COALESCE(current_setting('reserved_connections', true)::int, 0) AS capacity
            FROM pg_stat_activity
        """)
        if not rows:
            raise RuntimeError("Connection statistics unavailable")
        metrics = rows[0].cells
        total, idle, capacity = metrics["total"], metrics["idle"], metrics["capacity"]
        percent = 100 * total / capacity if capacity > 0 else 100.0
        high = percent >= 90 or (self.max_total_connections is not None and total > self.max_total_connections)
        status = "High connection usage" if high else "Connections healthy"
        idle_high = idle > self.max_idle_connections
        if idle_high:
            status += "; high idle in transaction"
        return make_finding(
            "connection.usage",
            "warning" if high or idle_high else "ok",
            f"{status}: {total}/{capacity} clients ({percent:.1f}%), {idle} idle in transaction",
            metrics={
                "clients": total,
                "capacity": capacity,
                "percent": percent,
                "idle_in_transaction": idle,
                "threshold_percent": 90,
                "max_idle_in_transaction": self.max_idle_connections,
            },
        )

    async def _get_total_connections(self) -> int:
        """Get the total number of database connections."""
        result = await self.sql_driver.execute_query("""
            SELECT COUNT(*) as count
            FROM pg_stat_activity
        """)
        result_list = [dict(x.cells) for x in result] if result else []
        return result_list[0]["count"] if result_list else 0

    async def _get_idle_connections(self) -> int:
        """Get the number of connections that are idle in transaction."""
        result = await self.sql_driver.execute_query("""
            SELECT COUNT(*) as count
            FROM pg_stat_activity
            WHERE state = 'idle in transaction'
        """)
        result_list = [dict(x.cells) for x in result] if result else []
        return result_list[0]["count"] if result_list else 0
