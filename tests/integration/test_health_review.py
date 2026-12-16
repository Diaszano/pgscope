"""Exercise health diagnostics and pagination on a real PostgreSQL server."""

import asyncio
from typing import LiteralString
from typing import cast

import psycopg
import pytest
from psycopg import sql

from pgscope.database_health.connection_health_calc import ConnectionHealthCalc
from pgscope.database_health.lock_health_calc import LockHealthCalc
from pgscope.database_health.sequence_health_calc import SequenceHealthCalc
from pgscope.pagination.eligibility import inspect_pageable_select
from pgscope.pagination.planner import build_page_query
from pgscope.sql import SqlDriver


@pytest.mark.asyncio
async def test_sequences_connections_locks_and_descending_pagination(multidb_postgres):
    dsn = multidb_postgres.uri("postgres", "app_development")
    async with await psycopg.AsyncConnection.connect(dsn, autocommit=True) as setup:
        await setup.execute("CREATE TABLE review_items (id bigint GENERATED ALWAYS AS IDENTITY (MAXVALUE 10000) PRIMARY KEY, note text)")
        await setup.execute("INSERT INTO review_items (id) OVERRIDING SYSTEM VALUE SELECT generate_series(1, 5)")
        await setup.execute("SELECT setval(pg_get_serial_sequence('review_items', 'id'), 9900)")

    driver = SqlDriver(engine_url=dsn)
    sequence_report = (await SequenceHealthCalc(driver).sequence_danger_check()).summary
    assert "100 advances remaining" in sequence_report
    assert "clients" in (await ConnectionHealthCalc(driver).connection_health_check()).summary
    query = await inspect_pageable_select("SELECT id FROM review_items ORDER BY id DESC", "keyset", driver)
    async with await psycopg.AsyncConnection.connect(dsn) as first, await psycopg.AsyncConnection.connect(dsn) as second:
        await first.execute("UPDATE review_items SET note = note WHERE id = 5")
        waiting = asyncio.create_task(second.execute("UPDATE review_items SET note = note WHERE id = 5"))
        try:
            report = ""
            for _ in range(50):
                report = (await LockHealthCalc(driver).lock_health_check()).summary
                if "blocked by PID" in report:
                    break
                await asyncio.sleep(0.1)
            assert "blocked by PID" in report
        finally:
            await first.rollback()
            await waiting

    seen = []
    last_key = None
    async with await psycopg.AsyncConnection.connect(dsn) as conn:
        while True:
            page = build_page_query(query, offset=None, last_key=last_key, limit=2)
            rows = await (await conn.execute(sql.SQL(cast(LiteralString, page.sql)), page.params)).fetchall()
            if not rows:
                break
            seen.extend(row[0] for row in rows)
            last_key = rows[-1][0]
    assert seen == [5, 4, 3, 2, 1]
