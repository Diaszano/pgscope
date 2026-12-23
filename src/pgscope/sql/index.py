import re
from dataclasses import dataclass
from typing import Any


@dataclass(frozen=True)
class IndexDefinition:
    """Immutable index configuration for hashing."""

    table: str
    columns: tuple[str, ...]
    using: str = "btree"

    def to_dict(self) -> dict[str, Any]:
        return {
            "table": self.table,
            "columns": list(self.columns),
            "using": self.using,
            "definition": self.definition,
        }

    @property
    def definition(self) -> str:
        return f"CREATE INDEX {self.name} ON {self.table} USING {self.using} ({', '.join(self.columns)})"

    @property
    def name(self) -> str:
        # The parts may hold quotes, a schema or an expression such as LOWER(column_name)
        parts = "_".join(re.sub(r"[^A-Za-z0-9_]+", "_", part).strip("_") for part in (self.table, *self.columns))
        suffix = "" if self.using == "btree" else f"_{self.using}"
        base = f"crystaldba_idx_{parts}_{len(self.columns)}"
        return f"{base}{suffix}"

    def __str__(self) -> str:
        return self.definition

    def __repr__(self) -> str:
        return f"IndexConfig(table='{self.table}', columns={self.columns}, using='{self.using}')"
