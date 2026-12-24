package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/Diaszano/pgscope/internal/domain/access"
)

// untrustedSQL looks only at pg_catalog and public, the schemas where the fixed search_path finds code.
// It is the query of the Python version, v0.12.3: keep its rules when changing it.
const untrustedSQL = `
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_proc AS p
    JOIN pg_catalog.pg_namespace AS n ON n.oid = p.pronamespace
    WHERE n.nspname IN ('pg_catalog', 'public')
      AND (
          (n.nspname = 'public' AND p.proname = ANY(@names::pg_catalog.text[]))
          OR (
              p.pronargs >= 1 AND p.pronargs - p.pronargdefaults <= 1
              AND (
                  p.proname = ANY(@value_fields::pg_catalog.text[])
                  OR (
                      p.proname = ANY(@row_fields::pg_catalog.text[])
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
              p.proname = ANY(@allowed::pg_catalog.text[])
              OR EXISTS (
                  SELECT 1 FROM pg_catalog.pg_type AS t
                  WHERE t.typnamespace = n.oid AND t.typname = p.proname AND t.typtype IN ('b', 'r', 'm')
              )
          )
      )
      AND NOT (
          (p.proname = ANY(@allowed::pg_catalog.text[]) OR p.proname = ANY(@names::pg_catalog.text[]))
          AND EXISTS (
              SELECT 1 FROM pg_catalog.pg_depend AS d
              JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
              WHERE d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass
                AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
                AND d.objid = p.oid AND d.deptype = 'e' AND e.extname = ANY(@extensions::pg_catalog.text[])
          )
      )
) OR EXISTS (  -- name(x) also converts x to a type, and a domain anywhere inside that type runs its CHECK
    SELECT 1 FROM pg_catalog.pg_type AS t
    JOIN pg_catalog.pg_namespace AS n ON n.oid = t.typnamespace
    WHERE n.nspname = 'public'
      AND (
          (  -- PostgreSQL does not convert to a composite type this way, and an enum runs no code
              t.typtype NOT IN ('c', 'e')
              AND (t.typname = ANY(@names::pg_catalog.text[]) OR t.typname = ANY(@value_fields::pg_catalog.text[]))
          )
          OR (t.typtype = 'd' AND t.typcategory = 'C' AND t.typname = ANY(@row_fields::pg_catalog.text[]))
      )
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_depend AS d
          JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
          WHERE d.classid = 'pg_catalog.pg_type'::pg_catalog.regclass
            AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
            AND d.objid = t.oid AND d.deptype = 'e' AND e.extname = ANY(@extensions::pg_catalog.text[])
      )
) OR EXISTS (
    SELECT 1 FROM pg_catalog.pg_operator AS o
    JOIN pg_catalog.pg_namespace AS n ON n.oid = o.oprnamespace
    WHERE n.nspname = 'public'
      AND o.oprname = ANY(@operators::pg_catalog.text[])
      AND NOT EXISTS (
          SELECT 1 FROM pg_catalog.pg_depend AS d
          JOIN pg_catalog.pg_extension AS e ON e.oid = d.refobjid
          WHERE d.classid = 'pg_catalog.pg_operator'::pg_catalog.regclass
            AND d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass
            AND d.objid = o.oid AND d.deptype = 'e' AND e.extname = ANY(@extensions::pg_catalog.text[])
      )
) OR EXISTS (
    SELECT 1 FROM pg_catalog.unnest(@types::pg_catalog.text[]) AS requested(name)
    WHERE NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_type AS t
        JOIN pg_catalog.pg_namespace AS n ON n.oid = t.typnamespace
        WHERE n.nspname = 'pg_catalog' AND t.typname = requested.name AND t.typtype <> 'd'
    )
) AS untrusted`

// Untrusted implements app.Session.
func (s session) Untrusted(ctx context.Context, n access.Names, functions, extensions []string) (bool, error) {
	if len(n.Functions)+len(n.Operators)+len(n.Types)+len(n.RowFields)+len(n.ValueFields) == 0 {
		return false, nil
	}
	args := pgx.NamedArgs{}
	for name, list := range map[string][]string{
		"names": n.Functions, "operators": n.Operators, "types": n.Types, "row_fields": n.RowFields,
		"value_fields": n.ValueFields, "allowed": functions, "extensions": extensions,
	} {
		// A nil list would arrive as NULL, and a comparison with NULL would hide an untrusted function.
		args[name] = append([]string{}, list...)
	}
	var untrusted bool
	if err := s.conn.QueryRow(ctx, untrustedSQL, args).Scan(&untrusted); err != nil {
		return false, publicError(ctx, err)
	}
	return untrusted, nil
}
