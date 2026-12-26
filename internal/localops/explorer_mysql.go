package localops

import (
	"context"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// The character set is named: in a container without a locale the client would take latin1
// and every other letter would be lost.
// mysql reads the statements from its input, so that a password is never an argument. A name
// stands in them as a hexadecimal literal, which holds no character of SQL; the database
// looks it up in information_schema and quotes what it finds before it is part of a
// statement.
const myClient = `exec mysql --default-character-set=utf8mb4 --connect-timeout=10 -u "$SD_USER" -N -B -r` + sqlDoc

func (h *handlers) mysql(ctx context.Context, container, user, password, script string) (clientRun, error) {
	return h.client(ctx, container, []string{"sh", "-c", myClient},
		[]string{"SD_USER=" + user, "MYSQL_PWD=" + password, "SD_SQL=SET SESSION sql_mode = '';\nSET NAMES utf8mb4;\n" + script})
}

func myValue(variable, value string) string {
	return "SET @" + variable + " = CONVERT(X'" + hex.EncodeToString([]byte(value)) + "' USING utf8mb4);\n"
}

const myDrop = "DROP USER IF EXISTS 'serverdock_reader'@'localhost';\n"

// The account is locked until it has its one right: a script that stops half way leaves
// one that cannot sign in.
const myCreate = `SET @q = CONCAT('CREATE USER ''serverdock_reader''@''localhost'' IDENTIFIED BY ', QUOTE(@pw), ' WITH MAX_USER_CONNECTIONS 2 ACCOUNT LOCK');
PREPARE s FROM @q;
EXECUTE s;
SET @q = CONCAT('GRANT SELECT ON ` + "`" + `', REPLACE(REPLACE(REPLACE(@db, '` + "`" + `', '` + "``" + `'), '_', '\\_'), '%', '\\%'), '` + "`" + `.* TO ''serverdock_reader''@''localhost''');
PREPARE g FROM @q;
EXECUTE g;
ALTER USER 'serverdock_reader'@'localhost' ACCOUNT UNLOCK;
`

func (h *handlers) myAccount(ctx context.Context, a agentops.ExplorerAccountArgs) error {
	// First of all: the general log would keep the password, which is set from hexadecimal.
	script := "SET SESSION sql_log_off = ON;\nSET SESSION lock_wait_timeout = 10;\n" + myDrop
	if a.Enable {
		script += myValue("pw", a.Password.Get()) + myValue("db", a.Database) + myCreate
	}
	run, err := h.mysql(ctx, a.Container, "root", a.AdminPassword.Get(), script)
	if err != nil {
		return err
	}
	if run.code != 0 {
		// 2006 and 2013: the connection went away, so the statement may have run.
		if a.Enable && (strings.Contains(run.errText, "ERROR 2006") || strings.Contains(run.errText, "ERROR 2013")) {
			return lostAccount()
		}
		return opErr(agent.CodeConflict, "the database did not change the read-only account")
	}
	return nil
}

const myBegin = "SET SESSION max_execution_time = 10000, lock_wait_timeout = 5, innodb_lock_wait_timeout = 5, wait_timeout = 15, group_concat_max_len = 4194304;\nSTART TRANSACTION READ ONLY;\n"

const myTables = `SELECT JSON_OBJECT('s', table_schema, 't', table_name, 'k', table_type, 'n', IFNULL(table_rows, -1))
FROM information_schema.tables WHERE table_schema = @db ORDER BY table_name LIMIT 501;
`

const myWhere = `table_schema = @db AND CAST(table_name AS BINARY) = CAST(@t AS BINARY)`

const myBase = `EXISTS (SELECT 1 FROM information_schema.tables b WHERE b.table_schema = @db AND CAST(b.table_name AS BINARY) = CAST(@t AS BINARY) AND b.table_type IN ('BASE TABLE', 'VIEW'))`

// The head, the columns, and the statement of the rows. # stands for the quoted name of a
// column. Every name in that statement is the catalogue's own (@name, column_name), never
// the one that was asked for.
const myRows = `SET @name = NULL;
SELECT table_name INTO @name FROM information_schema.tables WHERE ` + myWhere + ` AND table_type IN ('BASE TABLE', 'VIEW');
SELECT JSON_OBJECT('head', 1, 'n', IFNULL(t.table_rows, -1),
	'columns', (SELECT COUNT(*) FROM information_schema.columns WHERE ` + myWhere + `),
	'pk', (SELECT COUNT(*) FROM information_schema.statistics WHERE ` + myWhere + ` AND index_name = 'PRIMARY'))
FROM information_schema.tables t WHERE t.table_schema = @db AND CAST(t.table_name AS BINARY) = CAST(@t AS BINARY) AND t.table_type IN ('BASE TABLE', 'VIEW');
SELECT JSON_OBJECT('c', c.column_name, 'y', c.column_type, 'p', EXISTS (SELECT 1 FROM information_schema.statistics s
	WHERE s.table_schema = @db AND CAST(s.table_name AS BINARY) = CAST(@t AS BINARY) AND s.index_name = 'PRIMARY' AND s.column_name = c.column_name))
FROM information_schema.columns c WHERE c.table_schema = @db AND CAST(c.table_name AS BINARY) = CAST(@t AS BINARY) AND ` + myBase + `
ORDER BY c.ordinal_position LIMIT 100;
SET @cells = NULL;
SELECT GROUP_CONCAT(REPLACE(
	IF(data_type IN ('binary', 'varbinary', 'tinyblob', 'blob', 'mediumblob', 'longblob', 'bit', 'geometry', 'point', 'linestring', 'polygon', 'multipoint', 'multilinestring', 'multipolygon', 'geomcollection', 'vector'),
		'IF(# IS NULL, NULL, IF(OCTET_LENGTH(#) > 1048576, JSON_ARRAY(''large'', '''', OCTET_LENGTH(#)), JSON_ARRAY(''binary'', HEX(LEFT(#, 32)), OCTET_LENGTH(#))))',
		'IF(# IS NULL, NULL, IF(OCTET_LENGTH(#) > 1048576, JSON_ARRAY(''large'', '''', OCTET_LENGTH(#)), JSON_ARRAY(''text'', LEFT(CONVERT(# USING utf8mb4), 1024), OCTET_LENGTH(#), CHAR_LENGTH(CONVERT(# USING utf8mb4)) > 1024)))'),
	'#', CONCAT('` + "`" + `', REPLACE(column_name, '` + "`" + `', '` + "``" + `'), '` + "`" + `')) ORDER BY ordinal_position SEPARATOR ', ')
INTO @cells
FROM (SELECT column_name, data_type, ordinal_position FROM information_schema.columns WHERE ` + myWhere + ` AND ` + myBase + ` ORDER BY ordinal_position LIMIT 100) c;
SET @cols = NULL;
SELECT GROUP_CONCAT(CONCAT('` + "`" + `', REPLACE(column_name, '` + "`" + `', '` + "``" + `'), '` + "`" + `') ORDER BY ordinal_position SEPARATOR ', ')
INTO @cols FROM (SELECT column_name, ordinal_position FROM information_schema.columns WHERE ` + myWhere + ` AND ` + myBase + ` ORDER BY ordinal_position LIMIT 100) c;
SET @order = NULL;
SELECT GROUP_CONCAT(CONCAT('` + "`" + `', REPLACE(column_name, '` + "`" + `', '` + "``" + `'), '` + "`" + `') ORDER BY seq_in_index SEPARATOR ', ')
INTO @order FROM information_schema.statistics WHERE ` + myWhere + ` AND index_name = 'PRIMARY';
SET @q = IF(@cells IS NULL OR @name IS NULL, 'SELECT 1 FROM DUAL WHERE FALSE', CONCAT('SELECT JSON_ARRAY(', @cells, ') FROM (SELECT ', @cols, ' FROM ` + "`" + `', REPLACE(@db, '` + "`" + `', '` + "``" + `'), '` + "`" + `.` + "`" + `', REPLACE(@name, '` + "`" + `', '` + "``" + `'), '` + "`" + `',
	IF(@order IS NULL, '', CONCAT(' ORDER BY ', @order)), ' LIMIT 51 OFFSET ', @off, ') AS sd_page'));
PREPARE r FROM @q;
EXECUTE r;
`

func (h *handlers) myRead(ctx context.Context, a agentops.ExplorerReadArgs, res *agentops.ExplorerReadResult) error {
	script := myValue("db", a.Database)
	if a.What == agentops.ExplorerRows {
		if a.Schema != a.Database {
			return opErr(agent.CodeNotFound, "there is no such table")
		}
		script += myValue("t", a.Table) + "SET @off = " + strconv.Itoa(a.Offset) + ";\n" + myBegin + myRows
	} else {
		script += myBegin + myTables
	}
	run, err := h.mysql(ctx, a.Container, "serverdock_reader", a.Password.Get(), script)
	if err != nil {
		return err
	}
	if run.code != 0 {
		switch {
		// 1524: MySQL 8.4 answers some unknown accounts as if they used a plugin it lacks.
		// 3118: the account is locked, so turning on did not finish.
		case slices.ContainsFunc([]string{"ERROR 1045", "ERROR 1524", "ERROR 3118"}, func(code string) bool { return strings.Contains(run.errText, code) }):
			res.NoAccount = true
			return nil
		case strings.Contains(run.errText, "ERROR 3024") || strings.Contains(run.errText, "ERROR 1205"):
			return opErr(agent.CodeTimeout, explorerStopped)
		case strings.Contains(run.errText, "ERROR 1040") || strings.Contains(run.errText, "ERROR 1226"):
			return opErr(agent.CodeConflict, "busy, try again")
		case strings.Contains(run.errText, "ERROR 1044"):
			// The account exists and may not use the database: an old volume, or somebody
			// changed it.
			res.NoAccount = true
			return nil
		case slices.ContainsFunc([]string{"ERROR 1142", "ERROR 1143", "ERROR 1356", "ERROR 1370", "ERROR 1449"},
			func(code string) bool { return strings.Contains(run.errText, code) }):
			return opErr(agent.CodeConflict, explorerNotRead)
		case strings.Contains(run.errText, "ERROR 1792"):
			return opErr(agent.CodeConflict, explorerWrites)
		}
		return opErr(agent.CodeConflict, explorerNoAnswer)
	}
	if a.What == agentops.ExplorerRows {
		return rowsResult(run, res)
	}
	return tablesResult(run, res, map[string]string{"BASE TABLE": "table", "VIEW": "view"}, map[string]bool{"BASE TABLE": true, "VIEW": true})
}
