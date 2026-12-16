from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import make_finding


class BufferHealthCalc:
    def __init__(self, sql_driver: SqlDriver):
        self.sql_driver = sql_driver

    async def index_hit_rate(self, threshold: float = 0.95) -> HealthFinding:
        """Calculate the index cache hit rate.

        Returns:
            String describing the index cache hit rate as a percentage and comparison to threshold
        """
        result = await self.sql_driver.execute_query("""
            SELECT
                (sum(idx_blks_hit)) / nullif(sum(idx_blks_hit + idx_blks_read), 0) AS rate
            FROM
                pg_statio_user_indexes
        """)

        result_list = [dict(x.cells) for x in result] if result else []
        threshold_pct = threshold * 100

        if not result_list or result_list[0]["rate"] is None:
            return make_finding(
                "buffer.index_hit_rate",
                "unavailable",
                "No index cache statistics available.",
                metrics={"hit_rate_percent": None, "threshold_percent": threshold_pct},
            )

        hit_rate = float(result_list[0]["rate"]) * 100
        metrics = {"hit_rate_percent": hit_rate, "threshold_percent": threshold_pct}

        if hit_rate >= threshold_pct:
            return make_finding(
                "buffer.index_hit_rate", "ok", f"Index cache hit rate: {hit_rate:.1f}% (above {threshold_pct:.1f}% threshold)", metrics=metrics
            )
        return make_finding(
            "buffer.index_hit_rate", "warning", f"Index cache hit rate: {hit_rate:.1f}% (below {threshold_pct:.1f}% threshold)", metrics=metrics
        )

    async def table_hit_rate(self, threshold: float = 0.95) -> HealthFinding:
        """Calculate the table cache hit rate.

        Returns:
            String describing the table cache hit rate as a percentage and comparison to threshold
        """
        result = await self.sql_driver.execute_query("""
            SELECT
                sum(heap_blks_hit) / nullif(sum(heap_blks_hit + heap_blks_read), 0) AS rate
            FROM
                pg_statio_user_tables
        """)

        result_list = [dict(x.cells) for x in result] if result else []
        threshold_pct = threshold * 100

        if not result_list or result_list[0]["rate"] is None:
            return make_finding(
                "buffer.table_hit_rate",
                "unavailable",
                "No table cache statistics available.",
                metrics={"hit_rate_percent": None, "threshold_percent": threshold_pct},
            )

        hit_rate = float(result_list[0]["rate"]) * 100
        metrics = {"hit_rate_percent": hit_rate, "threshold_percent": threshold_pct}

        if hit_rate >= threshold_pct:
            return make_finding(
                "buffer.table_hit_rate", "ok", f"Table cache hit rate: {hit_rate:.1f}% (above {threshold_pct:.1f}% threshold)", metrics=metrics
            )
        return make_finding(
            "buffer.table_hit_rate", "warning", f"Table cache hit rate: {hit_rate:.1f}% (below {threshold_pct:.1f}% threshold)", metrics=metrics
        )
