"""Typed health findings; the text report is rendered from them."""

import math
from collections.abc import Mapping
from collections.abc import Sequence
from decimal import Decimal
from typing import Any
from typing import Literal

from pydantic import BaseModel
from pydantic import Field

Status = Literal["ok", "warning", "critical", "unavailable"]
Scope = Literal["database", "instance"]
Scalar = bool | int | float | str | None

MAX_ITEMS = 100

# check id -> (text label, scope); the health type is the part before the dot.
CHECKS: dict[str, tuple[str, Scope]] = {
    "index.invalid": ("Invalid index check", "database"),
    "index.duplicate": ("Duplicate index check", "database"),
    "index.bloat": ("Index bloat", "database"),
    "index.unused": ("Unused index check", "database"),
    "connection.usage": ("Connection health", "instance"),
    "vacuum.wraparound": ("Vacuum health", "database"),
    "sequence.capacity": ("Sequence health", "database"),
    "replication.status": ("Replication health", "instance"),
    "buffer.index_hit_rate": ("Buffer health for indexes", "database"),
    "buffer.table_hit_rate": ("Buffer health for tables", "database"),
    "locks.blocking": ("Lock health", "database"),
    "constraint.invalid": ("Constraint health", "database"),
    "transactions.long_running": ("Long transactions", "database"),
    "transactions.xmin_holders": ("Xmin holders", "instance"),
    "bloat.dead_tuples": ("Dead tuples", "database"),
    "database.activity": ("Database activity", "database"),
    "checkpoint.pressure": ("Checkpoint pressure", "instance"),
}

_SEVERITY: dict[str, int] = {"ok": 0, "unavailable": 1, "warning": 2, "critical": 3}


class HealthFinding(BaseModel):
    check: str
    health_type: str
    scope: Scope
    status: Status
    summary: str
    metrics: dict[str, Scalar] = Field(default_factory=dict)
    items: list[dict[str, Scalar]] = Field(default_factory=list)
    truncated: bool = False


class HealthReport(BaseModel):
    database: str
    status: Status
    findings: list[HealthFinding]

    def to_text(self) -> str:
        if not self.findings:
            return "No health checks were performed."
        text = ""
        for finding in self.findings:
            prefix = f"[database-scoped: {self.database}] " if finding.scope == "database" else "[instance-wide] "
            text += f"{CHECKS[finding.check][0]}: {prefix}{finding.summary}\n"
        return text


def _scalar(key: str, value: Any) -> Scalar:
    if isinstance(value, Decimal):
        if not value.is_finite():
            return None
        return int(value) if value == value.to_integral_value() else float(value)
    if isinstance(value, float) and not math.isfinite(value):
        return None
    if value is None or isinstance(value, (bool, int, float, str)):
        return value
    # Fail loudly: a stringified interval or timestamp would be a display value posing as data.
    raise TypeError(f"Health finding value {key!r} must be a JSON scalar, got {type(value).__name__}")


def make_finding(
    check: str,
    status: Status,
    summary: str,
    *,
    metrics: Mapping[str, Any] | None = None,
    items: Sequence[Mapping[str, Any]] = (),
    truncated: bool = False,
) -> HealthFinding:
    scope = CHECKS[check][1]
    return HealthFinding(
        check=check,
        health_type=check.split(".", 1)[0],
        scope=scope,
        status=status,
        summary=summary,
        metrics={k: _scalar(k, v) for k, v in (metrics or {}).items()},
        items=[{k: _scalar(k, v) for k, v in item.items()} for item in items[:MAX_ITEMS]],
        truncated=truncated or len(items) > MAX_ITEMS,
    )


def build_report(database: str, findings: list[HealthFinding]) -> HealthReport:
    status: Status = "ok"
    for finding in findings:
        if _SEVERITY[finding.status] > _SEVERITY[status]:
            status = finding.status
    return HealthReport(database=database, status=status, findings=findings)
