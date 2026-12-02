#!/bin/sh
# /cgi-bin/env?name=NAME answers the value NAME had when the container started (the container's own
# environment, which is PID 1's: busybox httpd clears the environment of a CGI script). An empty
# answer means the variable is not set. Added for the web UI's end-to-end test of environment variables.
head -c "${CONTENT_LENGTH:-0}" >/dev/null
echo "Content-type: text/plain"
echo
name="${QUERY_STRING#name=}"
case "$name" in
"" | *[!A-Za-z0-9_]*) echo "bad name"; exit 0 ;;
esac
tr '\000' '\n' </proc/1/environ | sed -n "s/^${name}=//p"
