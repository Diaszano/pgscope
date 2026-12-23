import importlib.util
import json
from datetime import timedelta
from decimal import Decimal
from ipaddress import IPv4Address
from uuid import UUID

import pytest

from pgscope.security.errors import PublicToolError


class GeneratedCursor:
    def __init__(self, count, row=None):
        self.count = count
        self.row = row
        self.fetched = 0
        self.requests = []

    async def fetchmany(self, size):
        self.requests.append(size)
        count = min(size, self.count - self.fetched)
        rows = [self.row if self.row is not None else {"id": self.fetched + i} for i in range(count)]
        self.fetched += count
        return rows

    async def fetchall(self):
        pytest.fail("Bounded queries must never fetchall")


def results_module():
    assert importlib.util.find_spec("pgscope.query_limits.results") is not None, "A bounded cursor reader must cap SQL results"
    from pgscope.query_limits import results

    return results


@pytest.mark.asyncio
async def test_large_query_fetches_bounded_rows():
    results = results_module()
    cursor = GeneratedCursor(1_000_000)
    result = await results.read_bounded_result(cursor, max_rows=200, max_result_bytes=2_097_152, timeout_seconds=15, safe_row_yielding=True)
    assert result.returned_rows == len(result.rows) == 200
    assert cursor.fetched == 201
    assert max(cursor.requests) <= 200
    assert result.truncated is True
    assert result.limit_reached == "max_rows"


@pytest.mark.asyncio
@pytest.mark.parametrize("count, truncated", [(0, False), (199, False), (200, False), (201, True)])
async def test_truncation_is_explicit(count, truncated):
    results = results_module()
    result = await results.read_bounded_result(
        GeneratedCursor(count),
        max_rows=200,
        max_result_bytes=2_097_152,
        timeout_seconds=15,
        safe_row_yielding=True,
    )
    assert result.returned_rows == min(count, 200)
    assert result.truncated is truncated
    assert result.limit_reached == ("max_rows" if truncated else None)


@pytest.mark.asyncio
async def test_utf8_and_metadata_included_in_byte_budget():
    results = results_module()
    cursor = GeneratedCursor(5_000, {"accent": "ação😀" * 300, "decimal": Decimal("1.25")})
    result = await results.read_bounded_result(cursor, max_rows=5_000, max_result_bytes=2_097_152, timeout_seconds=15)
    encoded = results.encode_bounded_result(result, max_result_bytes=2_097_152)
    payload = json.loads(encoded)
    assert len(encoded) <= 2_097_152
    assert len(encoded) > len(encoded.decode("utf-8"))
    assert payload["rows"][0]["accent"] == "ação😀" * 300
    assert payload["rows"][0]["decimal"] == "1.25"
    assert payload["returned_rows"] == len(payload["rows"]) < 5_000
    assert payload["truncated"] is True
    assert payload["limit_reached"] == "max_result_bytes"
    assert payload["timeout_seconds"] == 15
    assert payload["execution_time_ms"] >= 0


@pytest.mark.asyncio
async def test_first_row_too_big_is_typed_error():
    results = results_module()
    with pytest.raises(PublicToolError) as error:
        await results.read_bounded_result(GeneratedCursor(1, {"oversized": "x" * 1_000}), max_rows=200, max_result_bytes=300, timeout_seconds=15)
    assert error.value.code == "RESULT_TOO_LARGE"
    assert "x" * 20 not in str(error.value)


def test_encoder_rejects_oversized_existing_result():
    results = results_module()
    result = results.BoundedQueryResult([{"value": 1}], 1, False, None, 12, 15)
    with pytest.raises(PublicToolError) as error:
        results.encode_bounded_result(result, 1)
    assert error.value.code == "RESULT_TOO_LARGE"


@pytest.mark.asyncio
async def test_unproven_rows_are_reported_incomplete_without_lookahead():
    results = results_module()
    cursor = GeneratedCursor(201)
    result = await results.read_bounded_result(cursor, max_rows=200, max_result_bytes=2_097_152, timeout_seconds=15, safe_row_yielding=False)
    assert cursor.fetched == 200
    assert result.truncated is True
    assert result.limit_reached == "max_rows"


@pytest.mark.asyncio
async def test_lookahead_is_disabled_by_default():
    results = results_module()
    cursor = GeneratedCursor(201)
    result = await results.read_bounded_result(cursor, max_rows=200, max_result_bytes=2_097_152, timeout_seconds=15)
    assert cursor.fetched == 200
    assert result.truncated is True


@pytest.mark.asyncio
async def test_final_truncation_metadata_does_not_drop_first_row():
    results = results_module()
    with pytest.raises(PublicToolError) as error:
        await results.read_bounded_result(
            GeneratedCursor(1, {"value": "x" * 100}),
            max_rows=1,
            max_result_bytes=223,
            timeout_seconds=15,
            safe_row_yielding=False,
        )
    assert error.value.code == "RESULT_TOO_LARGE"


@pytest.mark.parametrize("value", [float("nan"), float("inf"), float("-inf")])
def test_encoder_rejects_non_json_float_values(value):
    results = results_module()
    result = results.BoundedQueryResult([{"value": value}], 1, False, None, 0, 15)
    with pytest.raises(PublicToolError) as error:
        results.encode_bounded_result(result, 2_097_152)
    assert error.value.code == "RESULT_TOO_LARGE"


@pytest.mark.asyncio
async def test_collecting_many_rows_does_not_reencode_previous_rows(monkeypatch):
    import pgscope.query_limits.results as results

    original = results.json.dumps
    sizes = []

    def count(value, **kwargs):
        if isinstance(value, dict) and "rows" in value:
            sizes.append(len(value["rows"]))
        return original(value, **kwargs)

    monkeypatch.setattr(results.json, "dumps", count)

    class Cursor:
        def __init__(self):
            self.rows = iter({"id": i} for i in range(300))

        async def fetchmany(self, size):
            from itertools import islice

            return list(islice(self.rows, size))

    result = await results.read_bounded_result(Cursor(), max_rows=400, max_result_bytes=100000, timeout_seconds=5)
    assert result.returned_rows == 300
    assert sum(sizes) <= 600


@pytest.mark.asyncio
async def test_unserializable_later_row_returns_prior_prefix():
    from pgscope.query_limits.results import read_bounded_result

    class Cursor:
        async def fetchmany(self, size):
            return [{"id": 1}, {"id": {(1, 2): 1}}]

    result = await read_bounded_result(Cursor(), max_rows=2, max_result_bytes=1000, timeout_seconds=5)
    assert result.rows == [{"id": 1}]
    assert result.truncated is True


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("value", "encoded"),
    [
        (UUID("12345678-1234-5678-1234-567812345678"), "12345678-1234-5678-1234-567812345678"),
        (timedelta(days=1, hours=2), "1 day, 2:00:00"),
        (b"\x01\xff", "01ff"),
        (IPv4Address("10.0.0.1"), "10.0.0.1"),
        (float("nan"), None),
        ([1.5, float("inf")], [1.5, None]),
    ],
)
async def test_postgres_types_are_encoded(value, encoded):
    results = results_module()
    result = await results.read_bounded_result(GeneratedCursor(1, {"v": value}), max_rows=10, max_result_bytes=10_000, timeout_seconds=5)
    assert json.loads(results.encode_bounded_result(result, 10_000))["rows"] == [{"v": encoded}]
