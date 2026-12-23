import pytest

import pgscope.server as app


@pytest.mark.asyncio
async def test_constraint_columns_come_only_from_the_requested_table(unrestricted_tools):
    with unrestricted_tools.admin("app_development") as conn:
        conn.execute("DROP TABLE IF EXISTS a, b, p CASCADE")
        conn.execute("CREATE TABLE p (x int, y int, PRIMARY KEY (y, x))")
        conn.execute("CREATE TABLE a (ax int, ay int, CONSTRAINT fk_p FOREIGN KEY (ax, ay) REFERENCES p (y, x))")
        conn.execute("CREATE TABLE b (bx int, by1 int, CONSTRAINT fk_p FOREIGN KEY (bx, by1) REFERENCES p (y, x))")
        for table in ("p", "a", "b"):
            conn.execute(f"ALTER TABLE {table} OWNER TO mcp_test_role")

    details = await app.database_inspection_service().get_object_details("public", "a")
    assert details["constraints"] == [{"name": "fk_p", "type": "FOREIGN KEY", "columns": ["ax", "ay"]}]
    details = await app.database_inspection_service().get_object_details("public", "p")
    assert next(c for c in details["constraints"] if c["type"] == "PRIMARY KEY")["columns"] == ["y", "x"]
