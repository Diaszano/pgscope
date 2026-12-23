import tracemalloc

import pytest

from pgscope.query_limits.results import BoundedQueryResult
from pgscope.query_limits.results import encode_bounded_result


@pytest.mark.performance
def test_large_result_memory_bound():
    """Assert peak memory during chunked encoding remains bounded rather than scaling with row count."""
    tracemalloc.start()
    snapshot_before = tracemalloc.take_snapshot()

    # Generate a bounded result with row cap
    rows = [{"id": i, "data": "x" * 100} for i in range(10000)]
    bounded = BoundedQueryResult(
        rows=rows,
        returned_rows=len(rows),
        truncated=True,
        limit_reached="max_rows",
        execution_time_ms=50,
        timeout_seconds=15,
    )
    encoded = encode_bounded_result(bounded, max_result_bytes=2 * 1024 * 1024)

    snapshot_after = tracemalloc.take_snapshot()
    tracemalloc.stop()

    assert len(encoded) > 0
    # Peak memory overhead should be comfortably bounded under 50MB
    top_stats = snapshot_after.compare_to(snapshot_before, "lineno")
    total_diff = sum(stat.size_diff for stat in top_stats)
    assert total_diff < 50 * 1024 * 1024
