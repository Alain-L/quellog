#!/bin/sh
# Custom entrypoint that starts syslog forwarding before PostgreSQL

# Configure busybox syslogd to forward to syslog-ng container via UDP
# -R: Remote logging to syslog-ng (172.20.0.100:514)
# -L: Also log to local /var/log/messages (optional, for debugging)
# -O: Don't write to /var/log/messages (we only want remote)
syslogd -n -R 172.28.0.100:514 &

# Wait a moment for syslogd to start
sleep 1

# Execute the original PostgreSQL entrypoint
exec docker-entrypoint.sh "$@"
