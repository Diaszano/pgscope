import re
from dataclasses import dataclass

from ..sql import SqlDriver
from .findings import HealthFinding
from .findings import make_finding


@dataclass
class SequenceMetrics:
    schema: str
    table: str
    column: str
    sequence: str
    column_type: str
    last_value: int
    max_value: int
    is_healthy: bool
    readable: bool = True

    @property
    def percent_used(self) -> float:
        """Calculate what percentage of the sequence has been used."""
        return (self.last_value / self.max_value) * 100 if self.max_value else 0


class SequenceHealthCalc:
    def __init__(self, sql_driver: SqlDriver, threshold: float = 0.9):
        """Initialize sequence health calculator.

        Args:
            sql_driver: SQL driver for database access
            threshold: Percentage (as decimal) of sequence usage that triggers warning
        """
        self.sql_driver = sql_driver
        self.threshold = threshold

    async def sequence_danger_check(self) -> HealthFinding:
        """Report capacity using PostgreSQL sequence definitions and visible values."""
        rows = await self.sql_driver.execute_query("""
            WITH associations AS (
                SELECT d.objid AS seq_oid, d.refobjid AS table_oid, d.refobjsubid AS attnum
                FROM pg_catalog.pg_depend d
                JOIN pg_catalog.pg_class sq ON sq.oid = d.objid AND sq.relkind = 'S'
                WHERE d.classid = 'pg_catalog.pg_class'::regclass
                  AND d.refclassid = 'pg_catalog.pg_class'::regclass AND d.deptype IN ('a', 'i')
                UNION
                SELECT d.refobjid, ad.adrelid, ad.adnum
                FROM pg_catalog.pg_depend d
                JOIN pg_catalog.pg_attrdef ad ON ad.oid = d.objid
                JOIN pg_catalog.pg_class sq ON sq.oid = d.refobjid AND sq.relkind = 'S'
                WHERE d.classid = 'pg_catalog.pg_attrdef'::regclass
                  AND d.refclassid = 'pg_catalog.pg_class'::regclass
            )
            SELECT ns.nspname AS schema, sq.relname AS sequence, tbl.relname AS table,
                   att.attname AS column, ps.last_value, seq.seqstart AS start_value,
                   seq.seqmin AS min_value, seq.seqmax AS max_value,
                   seq.seqincrement AS increment, seq.seqcycle AS cycle
            FROM associations a
            JOIN pg_catalog.pg_class sq ON sq.oid = a.seq_oid
            JOIN pg_catalog.pg_namespace ns ON ns.oid = sq.relnamespace
            JOIN pg_catalog.pg_class tbl ON tbl.oid = a.table_oid
            JOIN pg_catalog.pg_attribute att ON att.attrelid = a.table_oid AND att.attnum = a.attnum
            JOIN pg_catalog.pg_sequence seq ON seq.seqrelid = sq.oid
            LEFT JOIN pg_catalog.pg_sequences ps ON ps.schemaname = ns.nspname AND ps.sequencename = sq.relname
            WHERE NOT att.attisdropped
        """)
        metrics: dict[str, float] = {"count": 0, "over_threshold": 0, "unreadable": 0, "threshold_percent": self.threshold * 100}
        if not rows:
            return make_finding("sequence.capacity", "ok", "No sequences found in the database.", metrics=metrics)
        messages = []
        items = []
        over_threshold = 0
        for row in rows:
            value = row.cells
            name = f"{value['schema']}.{value['sequence']}"
            last = value["last_value"]
            identity = {"schema": value["schema"], "sequence": value["sequence"], "table": value["table"], "column": value["column"]}
            if last is None:
                messages.append(f"Sequence '{name}': last value unavailable or not yet called.")
                items.append({**identity, "percent_used": None, "advances_remaining": None})
                continue
            increment = value["increment"]
            limit = value["max_value"] if increment > 0 else value["min_value"]
            total = (limit - value["start_value"]) // increment + 1
            remaining = max(0, (limit - last) // increment)
            used = max(0.0, min(1.0, 1 - remaining / total))
            if used >= self.threshold:
                cycle = " (cycles)" if value["cycle"] else ""
                messages.append(
                    f"Sequence '{name}' used for {value['table']}.{value['column']}: {used * 100:.1f}% used, {remaining:,} advances remaining{cycle}."
                )
                items.append({**identity, "percent_used": used * 100, "advances_remaining": remaining})
                over_threshold += 1
        if messages:
            messages.append("Values may include preallocated sequence cache entries.")
            return make_finding(
                "sequence.capacity",
                "warning" if over_threshold else "unavailable",
                "\n".join(messages),
                metrics={**metrics, "count": len(items), "over_threshold": over_threshold, "unreadable": len(items) - over_threshold},
                items=items,
            )
        return make_finding("sequence.capacity", "ok", "All sequences have healthy usage levels.", metrics=metrics)

    def _parse_sequence_name(self, default_value: str) -> tuple[str, str]:
        """Parse schema and sequence name from default value expression.

        Handles formats like:
        - nextval('id_seq'::regclass)
        - nextval(('id_seq'::text)::regclass)
        - nextval('"UpperCaseSeq"'::regclass)
        - nextval('"Schema"."Seq"'::regclass)

        Note: Sequence names containing literal dots (e.g., "my.seq") are not
        supported and will be incorrectly parsed as schema.name.
        """
        # Extract the sequence reference from inside the single quotes
        # Handles both nextval('...') and nextval(('...'::text)::regclass)
        match = re.search(r"nextval\(\(?'([^']+)'", default_value)
        if not match:
            return "public", ""

        clean_value = match.group(1)
        # Remove quotes so sql.Identifier can add them correctly
        clean_value = clean_value.replace('"', "")

        # Split into schema and sequence
        parts = clean_value.split(".")
        if len(parts) == 1:
            return "public", parts[0]  # Default to public schema
        return parts[0], parts[1]
