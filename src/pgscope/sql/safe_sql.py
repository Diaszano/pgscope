from __future__ import annotations

import asyncio
import logging
import re
from contextlib import AbstractAsyncContextManager
from typing import Any
from typing import ClassVar
from typing import LiteralString

import pglast
from pglast.ast import A_ArrayExpr
from pglast.ast import A_Const
from pglast.ast import A_Expr
from pglast.ast import A_Indices
from pglast.ast import A_Indirection
from pglast.ast import A_Star
from pglast.ast import Alias
from pglast.ast import BitString
from pglast.ast import Boolean
from pglast.ast import BooleanTest
from pglast.ast import BoolExpr
from pglast.ast import CaseExpr
from pglast.ast import CaseWhen
from pglast.ast import CoalesceExpr
from pglast.ast import CollateClause
from pglast.ast import ColumnRef
from pglast.ast import CommonTableExpr
from pglast.ast import CreateExtensionStmt
from pglast.ast import DefElem
from pglast.ast import ExplainStmt
from pglast.ast import Float
from pglast.ast import FromExpr
from pglast.ast import FuncCall
from pglast.ast import GroupingFunc
from pglast.ast import GroupingSet
from pglast.ast import IndexElem
from pglast.ast import IndexStmt
from pglast.ast import Integer
from pglast.ast import JoinExpr
from pglast.ast import MinMaxExpr
from pglast.ast import NamedArgExpr
from pglast.ast import Node
from pglast.ast import NotifyStmt
from pglast.ast import NullTest
from pglast.ast import ParamRef
from pglast.ast import RangeFunction
from pglast.ast import RangeSubselect
from pglast.ast import RangeTableFunc
from pglast.ast import RangeTableFuncCol
from pglast.ast import RangeTableSample
from pglast.ast import RangeVar
from pglast.ast import RawStmt
from pglast.ast import ResTarget
from pglast.ast import RowCompareExpr
from pglast.ast import RowExpr
from pglast.ast import ScalarArrayOpExpr
from pglast.ast import SelectStmt
from pglast.ast import SortBy
from pglast.ast import SortGroupClause
from pglast.ast import SQLValueFunction
from pglast.ast import String
from pglast.ast import SubLink
from pglast.ast import TableFunc
from pglast.ast import TableSampleClause
from pglast.ast import TargetEntry
from pglast.ast import TypeCast
from pglast.ast import TypeName
from pglast.ast import VacuumRelation
from pglast.ast import VacuumStmt
from pglast.ast import VariableShowStmt
from pglast.ast import WindowClause
from pglast.ast import WindowDef
from pglast.ast import WindowFunc
from pglast.ast import WithClause
from pglast.enums import A_Expr_Kind
from pglast.enums import SubLinkType
from psycopg.sql import SQL
from psycopg.sql import Composable
from psycopg.sql import Literal

from ..query_limits.results import BoundedQueryResult
from ..security.errors import PublicToolError
from ..security.errors import SQLValidationError
from ..security.errors import log_public_error
from .sql_driver import SqlDriver

logger = logging.getLogger(__name__)

_BETWEEN_KINDS = {
    A_Expr_Kind.AEXPR_BETWEEN,
    A_Expr_Kind.AEXPR_NOT_BETWEEN,
    A_Expr_Kind.AEXPR_BETWEEN_SYM,
    A_Expr_Kind.AEXPR_NOT_BETWEEN_SYM,
}


def _operator_names(node: Any) -> list[tuple[str, ...]]:
    """Name parts of the operators a node uses, including those PostgreSQL looks up without the query spelling them."""
    written: Any = None
    if isinstance(node, A_Expr):
        if node.kind in _BETWEEN_KINDS:
            return [("<",), ("<=",), (">",), (">=",)]
        written = node.name
    elif isinstance(node, SubLink):
        if node.subLinkType == SubLinkType.ANY_SUBLINK and not node.operName:  # x IN (SELECT ...)
            return [("=",)]
        written = node.operName
    elif isinstance(node, SortBy):
        written = node.useOp
    elif (isinstance(node, CaseExpr) and node.arg) or (isinstance(node, JoinExpr) and (node.usingClause or node.isNatural)):
        return [("=",)]
    return [tuple(part.sval for part in written)] if written else []


def _field_names(path: Any) -> list[Any]:
    return [part.sval for part in path or () if isinstance(part, String)]


def _hypothetical_index_expressions(node: Any) -> list[Any]:
    """Expressions inside the text given to hypopg_create_index, which the planner may evaluate."""
    if not isinstance(node, FuncCall) or not isinstance(node.funcname, tuple) or node.funcname[-1].sval != "hypopg_create_index":
        return []
    argument: Any = node.args[0] if isinstance(node.args, tuple) and len(node.args) == 1 else None
    if not isinstance(argument, A_Const) or not isinstance(argument.val, String):
        raise SQLValidationError("The index definition must be a constant string")
    try:
        statements = pglast.parse_sql(argument.val.sval or "")
    except pglast.parser.ParseError as exc:
        raise SQLValidationError("Failed to parse the index definition") from exc
    expressions: list[Any] = []
    for statement in statements:
        index: Any = statement.stmt
        if not isinstance(index, IndexStmt):
            raise SQLValidationError("Only CREATE INDEX is allowed in an index definition")
        expressions.append(index.whereClause)
        elements = (*(index.indexParams or ()), *(index.indexIncludingParams or ()))
        expressions.extend(element.expr for element in elements if isinstance(element, IndexElem))
    return expressions


class SafeSqlDriver(SqlDriver):
    """A wrapper around any SqlDriver that only allows SELECT, EXPLAIN SELECT, and SHOW queries.

    Uses pglast to parse and validate SQL statements before execution.
    All other statement types (DDL, DML etc) are rejected.
    Performs deep validation of the query tree to prevent unsafe operations.
    """

    # Pattern to match pg_catalog schema qualification
    PG_CATALOG_PATTERN = re.compile(r"^pg_catalog\.(.+)$")
    # Pattern to validate LIKE expressions - must either start with % or end with %, but not both
    LIKE_PATTERN = re.compile(r"^[^%]+%$")

    ALLOWED_STMT_TYPES: ClassVar[set[type]] = {SelectStmt, ExplainStmt, VariableShowStmt}

    # Every entry must treat its arguments as data. Functions that run a text argument as SQL, or that
    # resolve a type named in it, stay out: this validation never sees that text.
    ALLOWED_FUNCTIONS: ClassVar[set[str]] = {
        # Aggregate functions
        "array_agg",
        "avg",
        "bit_and",
        "bit_or",
        "bool_and",
        "bool_or",
        "count",
        "every",
        "json_agg",
        "jsonb_agg",
        "json_object_agg",
        "jsonb_object_agg",
        "max",
        "min",
        "string_agg",
        "sum",
        "xmlagg",
        # Mathematical functions
        "abs",
        "cbrt",
        "ceil",
        "ceiling",
        "degrees",
        "div",
        "erf",
        "erfc",
        "exp",
        "factorial",
        "floor",
        "gcd",
        "lcm",
        "ln",
        "log",
        "log10",
        "min_scale",
        "mod",
        "pi",
        "power",
        "radians",
        "random",
        "random_normal",
        "round",
        "scale",
        "setseed",
        "sign",
        "sqrt",
        "trim_scale",
        "trunc",
        "width_bucket",
        "percentile_cont",
        "percentile_disc",
        "mode",
        # Trigonometric functions
        "acos",
        "acosd",
        "asin",
        "asind",
        "atan",
        "atand",
        "atan2",
        "atan2d",
        "cos",
        "cosd",
        "cot",
        "cotd",
        "sin",
        "sind",
        "tan",
        "tand",
        # Hyperbolic functions
        "sinh",
        "cosh",
        "tanh",
        "asinh",
        "acosh",
        "atanh",
        # Array functions and operators
        "array",
        "array_append",
        "array_cat",
        "array_dims",
        "array_fill",
        "array_length",
        "array_lower",
        "array_ndims",
        "array_position",
        "array_positions",
        "array_prepend",
        "array_remove",
        "array_replace",
        "array_sample",
        "array_shuffle",
        "array_to_string",
        "array_upper",
        "cardinality",
        "string_to_array",
        "trim_array",
        "unnest",
        "generate_series",
        "any",
        # String functions
        "ascii",
        "bit_length",
        "btrim",
        "char_length",
        "character_length",
        "chr",
        "concat",
        "concat_ws",
        "convert",
        "convert_from",
        "convert_to",
        "decode",
        "encode",
        "format",
        "initcap",
        "left",
        "length",
        "lower",
        "lpad",
        "ltrim",
        "md5",
        "normalize",
        "octet_length",
        "overlay",
        "parse_ident",
        "position",
        "quote_ident",
        "quote_literal",
        "quote_nullable",
        "repeat",
        "replace",
        "reverse",
        "right",
        "rpad",
        "rtrim",
        "split_part",
        "starts_with",
        "string_to_table",
        "strpos",
        "substr",
        "substring",
        "to_ascii",
        "to_bin",
        "to_hex",
        "to_oct",
        "translate",
        "trim",
        "upper",
        "unistr",
        "unicode_assigned",
        # Pattern matching functions
        "regexp_match",
        "regexp_matches",
        "regexp_replace",
        "regexp_split_to_array",
        "regexp_split_to_table",
        "regexp_substr",
        "regexp_count",
        "regexp_instr",
        "regexp_like",
        # Type casting functions
        "regclass",
        "to_char",
        "to_date",
        "to_number",
        "to_timestamp",
        # Information functions
        "current_catalog",
        "current_database",
        "current_query",
        "current_role",
        "current_schema",
        "current_schemas",
        "current_setting",
        "current_user",
        "pg_backend_pid",
        "pg_blocking_pids",
        "pg_conf_load_time",
        "pg_current_logfile",
        "pg_jit_available",
        "pg_safe_snapshot_blocking_pids",
        "pg_trigger_depth",
        "session_user",
        "system_user",
        "user",
        "version",
        "unicode_version",
        "icu_unicode_version",
        # Database object information functions
        "pg_column_size",
        "pg_column_compression",
        "pg_column_toast_chunk_id",
        "pg_database_size",
        "pg_indexes_size",
        "pg_get_indexdef",
        "pg_relation_filenode",
        "pg_relation_size",
        "pg_size_bytes",
        "pg_size_pretty",
        "pg_table_size",
        "pg_tablespace_size",
        "pg_total_relation_size",
        # Security privilege check functions
        "has_any_column_privilege",
        "has_column_privilege",
        "has_database_privilege",
        "has_foreign_data_wrapper_privilege",
        "has_function_privilege",
        "has_language_privilege",
        "has_parameter_privilege",
        "has_schema_privilege",
        "has_sequence_privilege",
        "has_server_privilege",
        "has_table_privilege",
        "has_tablespace_privilege",
        "has_type_privilege",
        "pg_has_role",
        "row_security_active",
        # JSON functions
        "json",
        "json_array_length",
        "jsonb_array_length",
        "json_each",
        "jsonb_each",
        "json_each_text",
        "jsonb_each_text",
        "json_extract_path",
        "jsonb_extract_path",
        "json_extract_path_text",
        "jsonb_extract_path_text",
        "json_object_keys",
        "jsonb_object_keys",
        "json_array_elements",
        "jsonb_array_elements",
        "json_array_elements_text",
        "jsonb_array_elements_text",
        "json_typeof",
        "jsonb_typeof",
        "json_strip_nulls",
        "jsonb_strip_nulls",
        "jsonb_set",
        "jsonb_set_path",
        "jsonb_set_lax",
        "jsonb_pretty",
        "json_build_array",
        "jsonb_build_array",
        "json_build_object",
        "jsonb_build_object",
        "json_object",
        "jsonb_object",
        "json_scalar",
        "json_serialize",
        "json_populate_record",
        "jsonb_populate_record",
        "jsonb_populate_record_valid",
        "json_populate_recordset",
        "jsonb_populate_recordset",
        "json_to_record",
        "jsonb_to_record",
        "json_to_recordset",
        "jsonb_to_recordset",
        "jsonb_insert",
        "jsonb_path_exists",
        "jsonb_path_match",
        "jsonb_path_query",
        "jsonb_path_query_array",
        "jsonb_path_query_first",
        "jsonb_path_exists_tz",
        "jsonb_path_match_tz",
        "jsonb_path_query_tz",
        "jsonb_path_query_array_tz",
        "jsonb_path_query_first_tz",
        "jsonbv_typeof",
        "to_json",
        "to_jsonb",
        "array_to_json",
        "row_to_json",
        # Object Info
        "pg_get_expr",
        "pg_get_functiondef",
        "pg_get_function_arguments",
        "pg_get_function_identity_arguments",
        "pg_get_function_result",
        "pg_get_catalog_foreign_keys",
        "pg_get_constraintdef",
        "pg_get_userbyid",
        "pg_get_keywords",
        "pg_get_partkeydef",
        # Encoding Functions
        "pg_basetype",
        "pg_client_encoding",
        "pg_encoding_to_char",
        "pg_char_to_encoding",
        # Object Definition/Information Functions
        "pg_get_serial_sequence",
        "pg_get_viewdef",
        "pg_get_ruledef",
        "pg_get_triggerdef",
        "pg_get_statisticsobjdef",
        # Type Information and Conversion
        "pg_typeof",
        "format_type",
        "to_regtype",
        "to_regtypemod",
        # Object Name/OID Translation
        "to_regclass",
        "to_regcollation",
        "to_regnamespace",
        "to_regoper",
        "to_regoperator",
        "to_regproc",
        "to_regprocedure",
        "to_regrole",
        # Index Property Functions
        "pg_index_column_has_property",
        "pg_index_has_property",
        "pg_indexam_has_property",
        # Schema Visibility Functions
        "pg_collation_is_visible",
        "pg_conversion_is_visible",
        "pg_function_is_visible",
        "pg_opclass_is_visible",
        "pg_operator_is_visible",
        "pg_opfamily_is_visible",
        "pg_statistics_obj_is_visible",
        "pg_table_is_visible",
        "pg_ts_config_is_visible",
        "pg_ts_dict_is_visible",
        "pg_ts_parser_is_visible",
        "pg_ts_template_is_visible",
        "pg_type_is_visible",
        # Date/Time Functions
        "age",  # Timestamps, and xid age in the health checks (read-only either way)
        "clock_timestamp",
        "current_date",
        "current_time",
        "current_timestamp",
        "date_part",
        "date_trunc",
        "extract",
        "isfinite",
        "justify_days",
        "justify_hours",
        "justify_interval",
        "localtime",
        "localtimestamp",
        "make_date",
        "make_interval",
        "make_time",
        "make_timestamp",
        "make_timestamptz",
        "now",
        "statement_timestamp",
        "timeofday",
        "transaction_timestamp",
        # Additional Type Conversion
        "cast",
        "text",
        "bool",
        "int2",
        "int4",
        "int8",
        "float4",
        "float8",
        "numeric",
        "date",
        "time",
        "timetz",
        "timestamp",
        "timestamptz",
        "interval",
        # ACL functions
        "acldefault",
        "aclexplode",
        "makeaclitem",
        # System/Configuration Information
        "pg_tablespace_location",  # Exposes filesystem paths
        "pg_tablespace_databases",  # Exposes system-wide information
        "pg_settings_get_flags",  # Exposes configuration details
        "pg_options_to_table",  # Exposes internal storage options
        # Transaction/WAL Information
        "pg_current_xact_id",  # Exposes transaction details
        "pg_current_snapshot",  # Exposes transaction snapshots
        "pg_snapshot_xip",  # Exposes in-progress transactions
        "pg_xact_commit_timestamp",  # Transaction timestamp details
        # Control Data Functions
        "pg_control_checkpoint",  # Internal checkpoint state
        "pg_control_system",  # Control file state
        "pg_control_init",  # Cluster initialization state
        "pg_control_recovery",  # Recovery state
        # WAL Functions
        "pg_available_wal_summaries",  # WAL summary information
        "pg_wal_summary_contents",  # WAL contents
        "pg_get_wal_summarizer_state",  # WAL summarizer state
        # Network Information
        "inet_client_addr",  # Client network details
        "inet_client_port",  # Client port information
        "inet_server_addr",  # Server network details
        "inet_server_port",  # Server port information
        # Temporary Schema Information
        "pg_my_temp_schema",  # Exposes temp schema OIDs
        "pg_is_other_temp_schema",  # Shows other sessions' temp schemas
        # Notification/Channel Information
        "pg_listening_channels",  # Shows active notification channels
        "pg_notification_queue_usage",  # Exposes notification queue state
        # Server State Information
        "pg_postmaster_start_time",  # Shows server start time
        # Recovery Information Functions (safe ones)
        "pg_is_in_recovery",
        "pg_last_wal_receive_lsn",  # Read-only; used by the replication lag health check
        "pg_last_wal_replay_lsn",
        "pg_last_xact_replay_timestamp",
        # Hypopg functions
        "hypopg_create_index",
        "hypopg_reset",
        "hypopg_relation_size",
        "hypopg_list_indexes",
        "hypopg_get_indexdef",
        "hypopg_hide_index",
        "hypopg_unhide_index",
        # XML Functions (read-only)
        "xml",
        "xmlcomment",
        "xmlconcat",
        "xmlelement",
        "xmlforest",
        "xmlpi",
        "xmlroot",
        "xmlexists",
        "xml_is_well_formed",
        "xml_is_well_formed_document",
        "xml_is_well_formed_content",
        "xpath",
        "xpath_exists",
        "xmltable",
        "xmlnamespaces",
        # Network/IP Address Functions
        "abbrev",
        "broadcast",
        "cidr_split",
        "family",
        "host",
        "hostmask",
        "inet_merge",
        "inet_same_family",
        "macaddr8_set7bit",
        "masklen",
        "netmask",
        "network",
        "set_bit",
        "set_masklen",
        # Full-Text Search Functions
        "array_to_tsvector",
        "get_current_ts_config",
        "numnode",
        "plainto_tsquery",
        "phraseto_tsquery",
        "querytree",
        "setweight",
        "strip",
        "to_tsquery",
        "to_tsvector",
        "ts_debug",
        "ts_delete",
        "ts_filter",
        "ts_headline",
        "ts_lexize",
        "ts_parse",
        "ts_rank",
        "ts_rank_cd",
        "ts_token_type",
        "tsvector_to_array",
        "websearch_to_tsquery",
        # Range Functions
        "isempty",
        "lower_inc",
        "upper_inc",
        "lower_inf",
        "upper_inf",
        "range_merge",
        # Geometry Functions
        "area",
        "center",
        "diameter",
        "height",
        "isclosed",
        "isopen",
        "npoints",
        "pclose",
        "popen",
        "radius",
        "width",
        # UUID Functions
        "gen_random_uuid",
        # Enum Functions
        "enum_first",
        "enum_last",
        "enum_range",
        # Sequence Functions (read-only)
        "currval",
        "lastval",
        # pg_trgm Functions
        "similarity",
        "show_trgm",
        "show_limit",
        "word_similarity",
        "strict_word_similarity",
        # pg_crypto Functions (read-only)
        "digest",
        "hmac",
        "encrypt",
        "gen_salt",
        "crypt",
        # earthdistance/cube Functions
        "earth_distance",
        "earth_box",
        "ll_to_earth",
        "earth_to_ll",
        "cube_distance",
        # fuzzystrmatch Functions
        "soundex",
        "difference",
        "levenshtein",
        "metaphone",
        "dmetaphone",
        # Window functions
        "row_number",
        "rank",
        "dense_rank",
        "percent_rank",
        "cume_dist",
        "ntile",
        "lag",
        "lead",
        "first_value",
        "last_value",
        "nth_value",
    }

    ALLOWED_NODE_TYPES: ClassVar[set[type]] = ALLOWED_STMT_TYPES | {
        # Basic SELECT components
        ResTarget,
        ColumnRef,
        A_Star,
        A_Const,
        A_Expr,
        BoolExpr,
        BooleanTest,
        NullTest,
        RangeVar,
        JoinExpr,
        FromExpr,
        WithClause,
        CommonTableExpr,
        # Basic operators
        A_Expr,
        BoolExpr,
        SubLink,
        MinMaxExpr,
        RowExpr,
        # EXPLAIN components
        ExplainStmt,
        DefElem,
        # SHOW components
        VariableShowStmt,
        # VACUUM and ANALYZE components
        VacuumStmt,
        VacuumRelation,  # ANALYZE t (cols); every VACUUM form is rejected by the is_vacuumcmd check
        # Sorting/grouping
        SortBy,
        SortGroupClause,
        # Constants and basic types
        Integer,
        Float,
        String,
        BitString,
        Boolean,
        RawStmt,
        ParamRef,
        SQLValueFunction,
        # Function calls and type casting
        FuncCall,
        TypeCast,
        DefElem,
        TypeName,
        Alias,
        CaseExpr,
        CaseWhen,
        RangeSubselect,
        CoalesceExpr,
        NamedArgExpr,
        RangeFunction,
        A_ArrayExpr,
        # Window functions
        WindowFunc,
        WindowDef,
        WindowClause,
        # Table functions
        TableFunc,
        RangeTableFunc,
        RangeTableFuncCol,
        # Array access
        A_Indirection,
        A_Indices,
        # GROUPING SETS, CUBE, ROLLUP
        GroupingSet,
        GroupingFunc,
        # Table sampling
        RangeTableSample,
        TableSampleClause,
        # Row comparison
        RowCompareExpr,
        # Collation
        CollateClause,
        # Others
        TargetEntry,
        # Additional expression types
        ScalarArrayOpExpr,  # ARRAY[...] @> or <@ operators
        NotifyStmt,  # NOTIFY command
    }

    ALLOWED_EXTENSIONS: ClassVar[set[str]] = {
        # Core PostgreSQL extensions
        "hypopg",
        "pg_stat_statements",
        "pg_trgm",
        "btree_gin",
        "btree_gist",
        "earthdistance",
        "cube",
        "fuzzystrmatch",
        "intarray",
        "pgcrypto",
        "hstore",
        "ltree",
        "xml2",
        "tablefunc",
        "tsm_system_rows",
        "tsm_system_time",
        "unaccent",
        "uuid-ossp",
        # Common extensions
        "adminpack",
        "amcheck",
        "bloom",
        "citext",
        "dict_int",
        "dict_xsyn",
        "file_fdw",
        "intagg",
        "isn",
        "lo",
        "pg_buffercache",
        "pg_freespacemap",
        "pg_prewarm",
        "pg_visibility",
        "pgrowlocks",
        "pgstattuple",
        "plpgsql",
        "seg",
        "spi",
        "sslinfo",
        # Foreign data wrappers
        "postgres_fdw",
        "dblink",
        "mysql_fdw",
        "mongo_fdw",
        "tds_fdw",
        "oracle_fdw",
        # Popular extensions
        "postgis",
        "pgrouting",
        "timescaledb",
        "pg_partman",
        "orafce",
        "pgaudit",
        "pgtap",
        "pgsphere",
        "pg_qualstats",
        "pg_hint_plan",
        "auto_explain",
        "pg_wait_sampling",
        "plv8",
        "pg_stat_monitor",
        "pg_cron",
        "pglogical",
        "pgq",
        "pgpool_adm",
        "pg_fuzzystrmatch",
        "pg_bigm",
        "pgvector",
        "rum",
        "zhparser",
        "ip4r",
        "chkpass",
        "tsvector2",
        "pg_stat_kcache",
        "wal2json",
        "pg_repack",
        # Programming languages
        "plperl",
        "plperlu",
        "plpython3u",
        "plpython",
        "pltcl",
        "pltclu",
        "pljava",
        "plrust",
        # AWS RDS extensions
        "aws_commons",
        "aws_s3",
        # Supabase extensions
        "h3",
        "pg_graphql",
        "pg_net",
        "pgjwt",
        "moddatetime",
        # Additional data types
        "age",
        "semver",
        "rdkit",
        "vector",
        # Distributed PostgreSQL
        "citus",
        # Other validated extensions
        "pg_tle",
        "pg_roaringbitmap",
        "pg_ivm",
        "pg_rational",
        "pg_partman_bgw",
        "q3c",
        "pg_track_settings",
        "pg_variables",
        "pg_walinspect",
        "pgmq",
        "address_standardizer",
        "address_standardizer_data_us",
        "postgis_raster",
        "postgis_sfcgal",
        "postgis_tiger_geocoder",
        "postgis_topology",
    }

    def __init__(self, sql_driver: SqlDriver, timeout: float | None = None):
        """Initialize with an underlying SQL driver and optional timeout.

        Args:
            sql_driver: The underlying SQL driver to wrap
            timeout: Optional timeout in seconds for query execution
        """
        self.sql_driver = sql_driver
        self.timeout = timeout

    @classmethod
    def validate_node(cls, node: Node) -> None:
        """Recursively validate a node and all its children"""
        # Check if node type is allowed
        if not isinstance(node, tuple(cls.ALLOWED_NODE_TYPES)):
            raise ValueError(f"Node type {type(node)} is not allowed")

        # Validate LIKE patterns
        if isinstance(node, A_Expr) and node.kind in (
            A_Expr_Kind.AEXPR_LIKE,
            A_Expr_Kind.AEXPR_ILIKE,
        ):
            # Get the right-hand side of the LIKE expression (the pattern)
            if isinstance(node.rexpr, A_Const) and node.rexpr.val is not None and getattr(node.rexpr.val, "sval", None) is not None:
                # Nothing to do for now
                pass
            else:
                raise ValueError("LIKE pattern must be a constant string")

        # Validate function calls
        if isinstance(node, FuncCall):
            function_parts = node.funcname
            parts = [part.sval for part in function_parts] if isinstance(function_parts, tuple) else []
            if not parts or (len(parts) > 1 and parts[:-1] != ["pg_catalog"]):
                raise ValueError("Untrusted function schema is not allowed")
            if parts[-1] not in cls.ALLOWED_FUNCTIONS:
                raise ValueError("Function is not allowed")
            cls._validate_children(_hypothetical_index_expressions(node))

        if any(len(parts) > 1 and parts[:-1] != ("pg_catalog",) for parts in _operator_names(node)):
            raise ValueError("Untrusted operator schema is not allowed")

        if isinstance(node, TypeName):
            type_parts = node.names
            if isinstance(type_parts, tuple) and len(type_parts) > 1 and tuple(part.sval for part in type_parts[:-1]) != ("pg_catalog",):
                raise ValueError("Untrusted type schema is not allowed")

        # Reject SELECT statements with locking clauses
        if isinstance(node, SelectStmt) and getattr(node, "lockingClause", None):
            raise ValueError("Locking clause on select is prohibited")

        # Reject EXPLAIN ANALYZE statements
        if isinstance(node, ExplainStmt):
            for option in node.options or []:
                if isinstance(option, DefElem) and option.defname == "analyze":
                    raise ValueError("EXPLAIN ANALYZE is not supported")

        # VACUUM cannot run inside the READ ONLY transaction block; ANALYZE (is_vacuumcmd False) is fine
        if isinstance(node, VacuumStmt) and node.is_vacuumcmd:
            raise ValueError("VACUUM is not allowed in restricted mode; ANALYZE is allowed")

        # Reject CREATE EXTENSION statements
        if isinstance(node, CreateExtensionStmt):
            if node.extname not in cls.ALLOWED_EXTENSIONS:
                raise ValueError(f"CREATE EXTENSION {node.extname} is not supported")

        # Recursively validate all attributes that might be nodes
        for attr_name in node.__slots__:  # pyright: ignore[reportAttributeAccessIssue]
            # Skip private attributes and methods
            if attr_name.startswith("_"):
                continue

            try:
                attr = getattr(node, attr_name)
            except AttributeError:
                # Skip attributes that don't exist (this is normal in pglast)
                continue

            cls._validate_children(attr)

    @classmethod
    def _validate_children(cls, attr: Any) -> None:
        """Validate every node in attr, descending into nested lists and tuples.

        RangeFunction.functions is a tuple of (FuncCall, coldeflist) tuples: without nested
        descent, functions called in FROM / LATERAL / ROWS FROM would skip the allowlist.
        """
        if isinstance(attr, Node):
            cls.validate_node(attr)
        elif isinstance(attr, (list, tuple)):
            for item in attr:
                cls._validate_children(item)

    def savepoint(self) -> AbstractAsyncContextManager[Any]:
        return self.sql_driver.savepoint()

    def validate(self, query: str) -> None:
        """Apply the restricted SQL policy before execution."""
        validate_restricted_sql(query)

    async def execute_query(
        self,
        query: LiteralString,
        params: list[Any] | None = None,
        force_readonly: bool = True,  # do not use value passed in
    ) -> list[SqlDriver.RowResult] | None:  # noqa: UP007
        """Execute a query after validating it is safe"""
        self.validate(query)

        # NOTE: Always force readonly=True in SafeSqlDriver regardless of what was passed
        if self.timeout:
            try:
                async with asyncio.timeout(self.timeout):
                    return await self.sql_driver.execute_query(
                        f"/* crystaldba */ {query}",
                        params=params,
                        force_readonly=True,
                    )
            except TimeoutError as e:
                log_public_error(logger, "restricted_query_timeout", e, level=logging.WARNING)
                raise PublicToolError("QUERY_TIMEOUT", "The query exceeded its time limit.", retryable=True) from e
            except Exception as e:
                log_public_error(logger, "restricted_execute_query", e)
                raise
        else:
            return await self.sql_driver.execute_query(
                f"/* crystaldba */ {query}",
                params=params,
                force_readonly=True,
            )

    async def execute_bounded_query(
        self,
        query: LiteralString,
        *,
        max_rows: int,
        max_result_bytes: int,
        timeout_seconds: int,
        safe_row_yielding: bool = False,
        params: tuple[object, ...] | None = None,
    ) -> BoundedQueryResult:
        from .sql_driver import query_for_validation

        self.validate(query_for_validation(query, params))
        return await self.sql_driver.execute_bounded_query(
            query,
            max_rows=max_rows,
            max_result_bytes=max_result_bytes,
            timeout_seconds=timeout_seconds,
            safe_row_yielding=safe_row_yielding,
            params=params,
        )

    @staticmethod
    def sql_to_query(sql: Composable) -> str:
        """Convert a SQL string to a query string."""
        return sql.as_string()

    @staticmethod
    def param_sql_to_query(query: str, params: list[Any]) -> str:
        """Convert a SQL string to a query string."""
        # Convert each parameter to a Literal only if it's not already a Composable
        sql_params = [p if isinstance(p, Composable) else Literal(p) for p in params]

        return SafeSqlDriver.sql_to_query(
            SQL(query).format(*sql_params)  # type: ignore
        )

    @staticmethod
    async def execute_param_query(sql_driver: SqlDriver, query: LiteralString, params: list[Any] | None = None) -> list[SqlDriver.RowResult] | None:
        """Execute a query after validating it is safe"""
        if params:
            query_params = SafeSqlDriver.param_sql_to_query(query, params)
            return await sql_driver.execute_query(query_params)  # type: ignore
        else:
            return await sql_driver.execute_query(query)


def validate_restricted_sql(sql: str) -> None:
    """Reject statements outside the restricted AST policy; database barriers remain mandatory."""
    try:
        statements = pglast.parse_sql(sql)
    except pglast.parser.ParseError as exc:
        raise SQLValidationError("Failed to parse SQL statement") from exc
    try:
        if not statements:
            raise ValueError("An SQL statement is required")
        for statement in statements:
            node = statement.stmt if isinstance(statement, RawStmt) else statement
            if not isinstance(node, tuple(SafeSqlDriver.ALLOWED_STMT_TYPES)):
                raise ValueError("Only SELECT, EXPLAIN SELECT and SHOW are allowed")
            SafeSqlDriver.validate_node(statement)
    except ValueError as exc:
        raise SQLValidationError("Error validating query: statement is not allowed") from exc


def validate_single_select(sql: str) -> SelectStmt:
    """Apply the restricted policy and require exactly one SELECT statement."""
    validate_restricted_sql(sql)
    statements = pglast.parse_sql(sql)
    if len(statements) != 1 or not isinstance(statements[0].stmt, SelectStmt):
        raise SQLValidationError("Exactly one SELECT statement is required")
    return statements[0].stmt


async def validate_restricted_function_resolution(cursor: Any, query: str) -> None:
    """Reject untrusted function/operator overloads and non-catalog type casts."""
    try:
        statements = pglast.parse_sql(query)
    except pglast.parser.ParseError:
        # Direct SqlDriver callers may use psycopg placeholders; SafeSqlDriver has already parsed its SQL.
        return
    names: set[str] = set()
    operators: set[str] = set()
    types: set[str] = set()
    # PostgreSQL reads x.name and (x).name as name(x) when there is no such column. In x.name, x is a row,
    # unless it stands for a function in FROM, which may return a plain value.
    qualified_names: set[tuple[str, str]] = set()
    value_fields: set[str] = set()
    function_aliases: set[str | None] = set()

    def visit(value: Any) -> None:
        if isinstance(value, FuncCall) and isinstance(value.funcname, tuple) and len(value.funcname) == 1:
            names.add(value.funcname[0].sval)
        if isinstance(value, ColumnRef):
            column_path = _field_names(value.fields)
            if len(column_path) > 1:
                qualified_names.add((column_path[-2], column_path[-1]))
        if isinstance(value, A_Indirection):
            value_fields.update(_field_names(value.indirection))
        if isinstance(value, RangeFunction):
            function_aliases.add(value.alias.aliasname if isinstance(value.alias, Alias) else None)
        if isinstance(value, TypeName):
            type_parts = value.names
            parts = [part.sval for part in type_parts] if isinstance(type_parts, tuple) else []
            if not parts or (len(parts) > 1 and parts[:-1] != ["pg_catalog"]):
                raise SQLValidationError("Error validating query: untrusted type resolution")
            types.add(parts[-1])
        if isinstance(value, Node):
            operators.update(parts[0] for parts in _operator_names(value) if len(parts) == 1)
            visit(_hypothetical_index_expressions(value))
            for attribute in value.__slots__:  # pyright: ignore[reportAttributeAccessIssue]
                if not attribute.startswith("_"):
                    visit(getattr(value, attribute, None))
        elif isinstance(value, (tuple, list)):
            for item in value:
                visit(item)

    visit(statements)
    # Without an alias, the function gets a name that PostgreSQL picks, so any qualifier may be it.
    value_fields |= {name for qualifier, name in qualified_names if None in function_aliases or qualifier in function_aliases}
    row_fields = {name for _, name in qualified_names} - value_fields
    if not any((names, operators, types, row_fields, value_fields)):
        return
    await cursor.execute(
        """
        SELECT EXISTS (
            SELECT 1 FROM pg_catalog.pg_proc AS p
            JOIN pg_catalog.pg_namespace AS n ON n.oid = p.pronamespace
            WHERE n.nspname IN ('pg_catalog', 'public')
              AND (
                  (n.nspname = 'public' AND p.proname = ANY(%(names)s::pg_catalog.text[]))
                  OR (
                      p.pronargs >= 1 AND p.pronargs - p.pronargdefaults <= 1
                      AND (
                          p.proname = ANY(%(value_fields)s::pg_catalog.text[])
                          OR (
                              p.proname = ANY(%(row_fields)s::pg_catalog.text[])
                              AND (  -- only a function that can take a row
                                  p.provariadic <> 0
                                  OR EXISTS (
                                      SELECT 1 FROM pg_catalog.pg_type AS a
                                      WHERE a.oid = p.proargtypes[0] AND a.typtype IN ('c', 'p', 'd')
                                        AND a.typname NOT IN ('internal', 'cstring')
                                  )
                                  OR EXISTS (
                                      SELECT 1 FROM pg_catalog.pg_cast AS c
                                      JOIN pg_catalog.pg_type AS s ON s.oid = c.castsource
                                      WHERE c.castcontext = 'i' AND s.typtype = 'c'
                                  )
                              )
                          )
                      )
                  )
              )
              AND NOT (  -- what an explicit call may use: the allowlist, and conversions to a built-in type
                  n.nspname = 'pg_catalog'
                  AND (
                      p.proname = ANY(%(allowed)s::pg_catalog.text[])
                      OR EXISTS (
                          SELECT 1 FROM pg_catalog.pg_type AS t
                          WHERE t.typnamespace = n.oid AND t.typname = p.proname AND t.typtype IN ('b', 'r', 'm')
                      )
                  )
              )
              AND NOT (
                  (p.proname = ANY(%(allowed)s::pg_catalog.text[]) OR p.proname = ANY(%(names)s::pg_catalog.text[]))
                  AND EXISTS (
                      SELECT 1 FROM pg_catalog.pg_depend AS d
                      JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
                      WHERE d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass
                        AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
                        AND d.objid = p.oid AND d.deptype = 'e' AND e.extname = ANY(%(extensions)s::pg_catalog.text[])
                  )
              )
        ) OR EXISTS (  -- name(x) also converts x to a type, and a domain anywhere inside that type runs its CHECK
            SELECT 1 FROM pg_catalog.pg_type AS t
            JOIN pg_catalog.pg_namespace AS n ON n.oid = t.typnamespace
            WHERE n.nspname = 'public'
              AND (
                  (  -- PostgreSQL does not convert to a composite type this way, and an enum runs no code
                      t.typtype NOT IN ('c', 'e')
                      AND (t.typname = ANY(%(names)s::pg_catalog.text[]) OR t.typname = ANY(%(value_fields)s::pg_catalog.text[]))
                  )
                  OR (t.typtype = 'd' AND t.typcategory = 'C' AND t.typname = ANY(%(row_fields)s::pg_catalog.text[]))
              )
              AND NOT EXISTS (
                  SELECT 1 FROM pg_catalog.pg_depend AS d
                  JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
                  WHERE d.classid = 'pg_catalog.pg_type'::pg_catalog.regclass
                    AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
                    AND d.objid = t.oid AND d.deptype = 'e' AND e.extname = ANY(%(extensions)s::pg_catalog.text[])
              )
        ) OR EXISTS (
            SELECT 1 FROM pg_catalog.pg_operator AS o
            JOIN pg_catalog.pg_namespace AS n ON n.oid = o.oprnamespace
            WHERE n.nspname = 'public'
              AND o.oprname = ANY(%(operators)s::pg_catalog.text[])
              AND NOT EXISTS (
                  SELECT 1 FROM pg_catalog.pg_depend AS d
                  JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
                  WHERE d.classid = 'pg_catalog.pg_operator'::pg_catalog.regclass
                    AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
                    AND d.objid = o.oid AND d.deptype = 'e' AND e.extname = ANY(%(extensions)s::pg_catalog.text[])
              )
        ) OR EXISTS (
            SELECT 1 FROM pg_catalog.unnest(%(types)s::pg_catalog.text[]) AS requested(name)
            WHERE NOT EXISTS (
                SELECT 1 FROM pg_catalog.pg_type AS t
                JOIN pg_catalog.pg_namespace AS n ON n.oid = t.typnamespace
                WHERE n.nspname = 'pg_catalog' AND t.typname = requested.name AND t.typtype <> 'd'
            )
        ) AS untrusted
        """,
        {
            "names": sorted(names),
            "row_fields": sorted(row_fields),
            "value_fields": sorted(value_fields),
            "allowed": sorted(SafeSqlDriver.ALLOWED_FUNCTIONS),
            "operators": sorted(operators),
            "types": sorted(types),
            "extensions": sorted(SafeSqlDriver.ALLOWED_EXTENSIONS),
        },
    )
    if (await cursor.fetchone())["untrusted"]:
        raise SQLValidationError("Error validating query: untrusted function resolution")
