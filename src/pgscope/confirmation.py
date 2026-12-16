"""Ask the user before a destructive statement runs.

A resolver returns `Elicit` or one of the string sentinels; the SDK wraps anything else as an accepted answer, so the
tool body calls `require_confirmation` on what it receives and the public error is raised inside the tool's own
error handling.
"""

import json
from typing import Any
from typing import Literal

from mcp.server.mcpserver.resolve import Elicit
from mcp.types import ClientCapabilities
from pydantic import BaseModel
from pydantic import Field
from pydantic import StrictBool

from pgscope.security.errors import PublicToolError
from pgscope.sql.destructive import destructive_reasons

ConfirmMode = Literal["when_supported", "required"]
CONFIRM_MODES: tuple[ConfirmMode, ...] = ("when_supported", "required")

NOT_NEEDED = "not_needed"
UNAVAILABLE = "unavailable"
MAX_SQL_SHOWN = 2000


class Confirm(BaseModel):
    confirm: StrictBool = Field(description="Run this statement")


def _can_ask(capabilities: ClientCapabilities | None) -> bool:
    # Same condition the SDK applies before sending a form elicitation.
    elicitation = capabilities.elicitation if capabilities else None
    return elicitation is not None and (elicitation.form is not None or elicitation.url is None)


def confirmation_request(
    sql: str,
    database: str | None,
    capabilities: ClientCapabilities | None,
    mode: ConfirmMode,
    *,
    first_statement_runs: bool = True,
) -> Elicit[Confirm] | str:
    reasons = destructive_reasons(sql, first_statement_runs=first_statement_runs)
    if not reasons:
        return NOT_NEEDED
    if not _can_ask(capabilities):
        return UNAVAILABLE if mode == "required" else NOT_NEEDED
    shown = sql if len(sql) <= MAX_SQL_SHOWN else f"{sql[:MAX_SQL_SHOWN]}\n... ({len(sql) - MAX_SQL_SHOWN} more characters omitted)"
    # Reasons come from the whole statement and go first, so nothing past the cut is hidden.
    # The database name is quoted so a crafted value cannot add lines of its own to the question.
    target = json.dumps(database) if database else "the default database"
    return Elicit(f"This statement cannot be undone ({', '.join(reasons)}). Run it on {target}?\n\n{shown}", Confirm)


def require_confirmation(outcome: Any) -> None:
    """Raise unless `outcome` allows the statement to run. `None` is a direct call that never went through MCP."""
    if outcome is None:
        return
    data = getattr(outcome, "data", None)
    if data == NOT_NEEDED:
        return
    if data == UNAVAILABLE:
        raise PublicToolError(
            "CONFIRMATION_UNAVAILABLE",
            "This statement needs user confirmation, which this client does not support. It was not run.",
        )
    if not (getattr(outcome, "action", None) == "accept" and isinstance(data, Confirm) and data.confirm):
        raise PublicToolError("CONFIRMATION_DECLINED", "The statement was not confirmed and was not run.")
