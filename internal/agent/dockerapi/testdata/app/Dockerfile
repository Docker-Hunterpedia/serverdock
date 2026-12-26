# The integration tests' app image (CI builds it and pushes it to a local
# registry:2 on 127.0.0.1:5000). A static page on 8080, and /cgi-bin/id, which
# answers GET and POST (busybox httpd answers a POST to a static file with 501)
# with "app-<hostname>": the container's own id, so a test can tell which
# container answered. The script reads the request body (Content-Length bytes)
# before it answers: busybox httpd closes the connection as soon as the script
# is done, and a proxy that is still writing the body of a POST to it would see
# the connection fail and abort the response (measured, ~1 in 4,000 requests).
# The container prints two lines at start ("sd-testapp starts" and "sd-testapp ready
# <hostname>", then httpd takes over as PID 1), so a deploy log has a known line of output to
# keep. The known line is the second one: a log search leaves out the first line it reads.
# Plan 0005 adds two more scripts:
#   /cgi-bin/data  POST stores the body in /data/file, then (POST and GET) answers the
#                  file's content: a mounted volume or bind keeps it across deploys.
#   /cgi-bin/peer?name=<host>  fetches http://<host>:8080/cgi-bin/id from inside the
#                  container and answers what it got (200), or 502 when the name does
#                  not resolve or the peer does not answer: a health path that is
#                  healthy only once a peer service is reachable by name.
# The web UI's end-to-end test adds one more:
#   /cgi-bin/env?name=<NAME>  answers the value the container was started with for NAME (its
#                  own environment, read from PID 1; busybox httpd clears the CGI script's).
# busybox:1, pinned by digest (the multi-arch index).
FROM busybox:1@sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4
RUN mkdir -p /www/cgi-bin /data && echo ok > /www/index.html \
 && printf '#!/bin/sh\nhead -c "${CONTENT_LENGTH:-0}" >/dev/null\necho "Content-type: text/plain"\necho\necho "app-$(hostname)"\n' > /www/cgi-bin/id \
 && printf '#!/bin/sh\nif [ "$REQUEST_METHOD" = POST ]; then head -c "${CONTENT_LENGTH:-0}" > /data/file; fi\necho "Content-type: text/plain"\necho\ncat /data/file 2>/dev/null\n' > /www/cgi-bin/data \
 && printf '#!/bin/sh\nname="${QUERY_STRING#name=}"\nhead -c "${CONTENT_LENGTH:-0}" >/dev/null\nif out=$(wget -q -T 3 -O - "http://$name:8080/cgi-bin/id" 2>&1); then\n echo "Content-type: text/plain"; echo; echo "$out"\nelse\n echo "Status: 502 Bad Gateway"; echo "Content-type: text/plain"; echo; echo "peer $name: $out"\nfi\n' > /www/cgi-bin/peer \
 && chmod +x /www/cgi-bin/id /www/cgi-bin/data /www/cgi-bin/peer
COPY env.cgi /www/cgi-bin/env
RUN chmod +x /www/cgi-bin/env
EXPOSE 8080
CMD ["sh", "-c", "echo \"sd-testapp starts\"; echo \"sd-testapp ready $(hostname)\"; exec httpd -f -p 8080 -h /www"]
