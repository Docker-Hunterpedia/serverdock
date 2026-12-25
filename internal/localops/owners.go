package localops

import (
	"context"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// A dump is loaded with all rights, and loading it runs expressions that are in it (CHECK
// constraints, domains, materialized views, indexes): whoever owns an object may have written
// one. So an upgrade asks that nothing is owned by a role that does not have those rights
// already: not the database's user, not a superuser and not able to become one by SET ROLE.

// postgresOwners lists, one line per such role, what it owns in any database and which
// databases are its own. pg_shdepend has the owners of all databases; only the current one's
// objects can be named. Default privileges and user mappings run nothing, and temporary
// objects are not dumped. Predefined roles are pinned there, so their objects in the current
// database, the one that is dumped, are read from the catalogs.
const postgresOwners = `WITH cur AS (SELECT oid FROM pg_database WHERE datname = current_database()),
own AS (SELECT oid FROM pg_namespace n WHERE ` + postgresSchemas + `),
o(role, what) AS (
 SELECT r.rolname::text, coalesce(i.type || ' ' || i.identity, 'objects in database ' || d.datname)
  FROM pg_shdepend s CROSS JOIN cur JOIN pg_roles r ON r.oid = s.refobjid LEFT JOIN pg_database d ON d.oid = s.dbid
  LEFT JOIN LATERAL pg_identify_object(s.classid, s.objid, s.objsubid) i ON s.dbid IN (0, cur.oid)
  WHERE s.deptype = 'o' AND s.refclassid = 'pg_authid'::regclass AND s.classid NOT IN ('pg_default_acl'::regclass, 'pg_user_mapping'::regclass)
  AND coalesce(i.schema, '') !~ '^pg_(toast_)?temp_'
 UNION SELECT pg_get_userbyid(relowner)::text, 'relation ' || oid::regclass::text FROM pg_class WHERE relnamespace IN (SELECT oid FROM own) AND pg_get_userbyid(relowner) ~ '^pg_'
 UNION SELECT pg_get_userbyid(proowner)::text, 'function ' || oid::regprocedure::text FROM pg_proc WHERE pronamespace IN (SELECT oid FROM own) AND pg_get_userbyid(proowner) ~ '^pg_'
 UNION SELECT pg_get_userbyid(typowner)::text, 'type ' || oid::regtype::text FROM pg_type WHERE typnamespace IN (SELECT oid FROM own) AND typrelid = 0 AND pg_get_userbyid(typowner) ~ '^pg_'
 UNION SELECT pg_get_userbyid(nspowner)::text, 'schema ' || nspname FROM pg_namespace WHERE oid IN (SELECT oid FROM own) AND pg_get_userbyid(nspowner) ~ '^pg_' AND NOT (nspname = 'public' AND pg_get_userbyid(nspowner) = 'pg_database_owner'))
SELECT left(role, 30) || ' owns ' || string_agg(left(what, 38), ', ' ORDER BY what) FILTER (WHERE k <= 2) || CASE WHEN count(*) > 2 THEN ' and ' || count(*) - 2 || ' more' ELSE '' END AS n
 FROM (SELECT role, what, row_number() OVER (PARTITION BY role ORDER BY what) AS k FROM o
  WHERE role <> current_user AND NOT EXISTS (SELECT 1 FROM pg_roles m, pg_roles su WHERE m.rolname = o.role AND su.rolsuper AND pg_has_role(m.oid, su.oid, 'SET'))) q
 GROUP BY role`

// otherOwners refuses a helper's database in which another role owns something: asked again
// with the app stopped, as the last thing before the dump.
func (h *handlers) otherOwners(ctx context.Context, id string, env []string) error {
	out, _, code, err := h.run(ctx, id, []string{"sh", "-c", postgresNoLimit + `exec psql -XAtq -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "${POSTGRES_DB:-$POSTGRES_USER}" <<'SDEOF'
` + postgresSession + `
` + postgresOwners + ` ORDER BY 1;
SDEOF`}, env)
	if err != nil {
		return err
	}
	if code != 0 || len(out) >= maxOutput {
		return opErr(agent.CodeDocker, "the database's owners could not be read (exit %d)", code)
	}
	if out = strings.TrimSpace(out); out == "" {
		return nil
	}
	roles := strings.Split(out, "\n")
	if len(roles) > 4 {
		roles = append(roles[:4], strconv.Itoa(len(roles)-4)+" more roles")
	}
	return opErr(agent.CodePolicy, "loading the data would run the code of other roles with all rights: %s. Run the upgrade check for what to do",
		agent.CleanText(strings.Join(roles, "; "), 400))
}
