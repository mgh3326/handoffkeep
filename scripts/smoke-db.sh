# shellcheck shell=bash
# The database side of the two release smokes (hk 12356), on a postgres:// or
# a mysql:// maintenance address. Sourced, never run. smoke_db_use picks the
# engine from the address; the other functions act on that server.
#
# PostgreSQL needs createdb, dropdb and psql; MySQL needs the mysql client.

# smoke_db_use MAINTENANCE_URL: sets smoke_db_engine. The address holds a
# password, so a refusal does not print it.
smoke_db_use() {
	smoke_db_admin=$1
	case $1 in
	postgres://* | postgresql://*) smoke_db_engine=postgres ;;
	mysql://*) smoke_db_engine=mysql ;;
	*)
		printf 'smoke-db: the maintenance address must be postgres:// or mysql://\n' >&2
		return 1
		;;
	esac
}

# The address reaches python3 through its environment: any user on the host can
# read a process's arguments, not its environment.

# smoke_db_url NAME: the maintenance address with NAME as its database.
smoke_db_url() {
	SMOKE_DB_URL=$smoke_db_admin python3 -c 'import os, sys, urllib.parse; u = urllib.parse.urlsplit(os.environ["SMOKE_DB_URL"]); print(urllib.parse.urlunsplit((u.scheme, u.netloc, "/" + sys.argv[1], u.query, u.fragment)))' "$1"
}

# smoke_db_host: the maintenance server's IPv4 address.
smoke_db_host() {
	SMOKE_DB_URL=$smoke_db_admin python3 -c 'import os, socket, urllib.parse; print(socket.gethostbyname(urllib.parse.urlsplit(os.environ["SMOKE_DB_URL"]).hostname))'
}

# smoke_mysql ARGS...: the mysql client on the MySQL maintenance server. The
# password goes through the environment, not the command line.
smoke_mysql() {
	local parts host port user password
	parts=$(SMOKE_DB_URL=$smoke_db_admin python3 -c 'import os, urllib.parse; u = urllib.parse.urlsplit(os.environ["SMOKE_DB_URL"]); print(u.hostname); print(u.port or 3306); print(urllib.parse.unquote(u.username or "")); print(urllib.parse.unquote(u.password or ""))') || return 1
	{
		IFS= read -r host
		IFS= read -r port
		IFS= read -r user
		IFS= read -r password || password=''
	} <<< "$parts"
	MYSQL_PWD=$password mysql --protocol=TCP --host="$host" --port="$port" --user="$user" --batch --skip-column-names "$@"
}

# smoke_db_create NAME: fails when NAME already exists, so a caller that drops
# NAME only after this succeeds never drops a database it did not create.
smoke_db_create() {
	if [[ "$smoke_db_engine" == mysql ]]; then
		smoke_mysql -e "CREATE DATABASE \`$1\` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin"
	else
		createdb --maintenance-db="$smoke_db_admin" "$1"
	fi
}

smoke_db_drop() {
	if [[ "$smoke_db_engine" == mysql ]]; then
		smoke_mysql -e "DROP DATABASE IF EXISTS \`$1\`"
	else
		dropdb --if-exists --maintenance-db="$smoke_db_admin" "$1"
	fi
}
