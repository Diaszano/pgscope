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


@pytest.mark.asyncio
async def test_open_transaction_and_dead_tuples_are_reported(multidb_postgres):
    from pgscope.database_health.bloat_health_calc import BloatHealthCalc
    from pgscope.database_health.transaction_health_calc import TransactionHealthCalc

    dsn = multidb_postgres.uri("postgres", "app_development")
    async with await psycopg.AsyncConnection.connect(dsn, autocommit=True) as setup:
        await setup.execute("CREATE TABLE churned (id int, note text) WITH (autovacuum_enabled = false)")
        await setup.execute("INSERT INTO churned SELECT g, 'x' FROM generate_series(1, 20000) g")
        await setup.execute("DELETE FROM churned")
        await setup.execute("ANALYZE churned")

    driver = SqlDriver(engine_url=dsn)
    async with await psycopg.AsyncConnection.connect(dsn) as holder:
        cursor = await holder.execute("SELECT pg_backend_pid()")
        fetched = await cursor.fetchone()
        assert fetched is not None
        holder_pid = fetched[0]
        finding = await TransactionHealthCalc(driver, warning_seconds=0).long_running_check()
        assert finding.status == "warning"
        assert holder_pid in [item["pid"] for item in finding.items]
        await holder.rollback()

    dead = None
    for _ in range(50):
        dead = await BloatHealthCalc(driver, min_dead_tuples=1000).dead_tuples_check()
        if dead.status == "warning":
            break
        await asyncio.sleep(0.1)
    assert dead is not None and dead.status == "warning", dead
    churned = next(item for item in dead.items if item["table"] == "churned")
    assert isinstance(churned["dead_tuples"], int) and churned["dead_tuples"] >= 1000
    assert churned["dead_percent"] == 100.0


@pytest.mark.asyncio
async def test_role_without_stats_access_reports_hidden_sessions(multidb_postgres):
    from pgscope.database_health.transaction_health_calc import TransactionHealthCalc

    with multidb_postgres.admin() as conn:
        conn.execute("CREATE ROLE health_lowpriv LOGIN PASSWORD 'lowpriv-test'")
        conn.execute("GRANT CONNECT ON DATABASE app_development TO health_lowpriv")
    lowpriv_dsn = f"postgresql://health_lowpriv:lowpriv-test@{multidb_postgres.host}:{multidb_postgres.port}/app_development"

    async with await psycopg.AsyncConnection.connect(multidb_postgres.uri("postgres", "app_development")) as holder:
        await holder.execute("SELECT 1")
        finding = await TransactionHealthCalc(SqlDriver(engine_url=lowpriv_dsn), warning_seconds=0).long_running_check()
        await holder.rollback()

    assert finding.status == "unavailable"
    assert isinstance(finding.metrics["hidden_sessions"], int) and finding.metrics["hidden_sessions"] >= 1
    assert finding.items == []
