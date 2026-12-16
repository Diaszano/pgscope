from decimal import Decimal

import pytest

from pgscope.database_health.findings import MAX_ITEMS
from pgscope.database_health.findings import build_report
from pgscope.database_health.findings import make_finding


def test_make_finding_fills_type_and_scope_from_check():
    f = make_finding("connection.usage", "ok", "s")
    assert (f.health_type, f.scope) == ("connection", "instance")
    assert make_finding("index.bloat", "ok", "s").scope == "database"


def test_items_are_capped_and_count_stays_real():
    f = make_finding("index.unused", "warning", "long text", metrics={"count": 250}, items=[{"index": f"i{n}"} for n in range(250)])
    assert len(f.items) == MAX_ITEMS
    assert f.truncated is True
    assert f.metrics["count"] == 250
    assert f.summary == "long text"


def test_decimal_becomes_json_number():
    f = make_finding("buffer.index_hit_rate", "ok", "s", metrics={"hit_rate_percent": Decimal("99.5")}, items=[{"n": Decimal("3")}])
    dumped = f.model_dump(mode="json")
    assert dumped["metrics"]["hit_rate_percent"] == 99.5
    assert dumped["items"][0]["n"] == 3
    assert isinstance(dumped["items"][0]["n"], int)


def test_report_status_is_worst_finding():
    unavailable = make_finding("buffer.index_hit_rate", "unavailable", "a")
    warning = make_finding("locks.blocking", "warning", "b")
    ok = make_finding("index.invalid", "ok", "c")
    assert build_report("db", [unavailable, warning, ok]).status == "warning"
    assert build_report("db", [ok, unavailable]).status == "unavailable"
    assert build_report("db", [ok]).status == "ok"


def test_to_text_matches_current_format():
    r = build_report("app", [make_finding("index.invalid", "ok", "No invalid indexes found."), make_finding("replication.status", "ok", "r")])
    assert r.to_text() == "Invalid index check: [database-scoped: app] No invalid indexes found.\nReplication health: [instance-wide] r\n"


def test_empty_report_text():
    assert build_report("app", []).to_text() == "No health checks were performed."


def test_unknown_check_is_rejected():
    with pytest.raises(KeyError):
        make_finding("nope.nope", "ok", "s")


def test_non_finite_decimal_becomes_none():
    f = make_finding(
        "buffer.index_hit_rate", "ok", "s", metrics={"a": Decimal("Infinity"), "b": Decimal("NaN"), "c": float("nan"), "d": float("inf")}
    )
    assert f.metrics == {"a": None, "b": None, "c": None, "d": None}


def test_non_scalar_value_is_rejected_instead_of_stringified():
    from datetime import timedelta

    with pytest.raises(TypeError, match="wait"):
        make_finding("locks.blocking", "warning", "s", items=[{"wait": timedelta(seconds=3)}])


def test_critical_outranks_every_other_status():
    findings = [
        make_finding("locks.blocking", "warning", "b"),
        make_finding("vacuum.wraparound", "critical", "c"),
        make_finding("buffer.index_hit_rate", "unavailable", "a"),
    ]
    assert build_report("db", findings).status == "critical"
