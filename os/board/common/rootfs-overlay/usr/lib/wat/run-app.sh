#!/bin/sh
#
# Respawn wrapper for wa-transcriber: send stdout and stderr to /tmp/app.log
# so startup errors, panics and connection state are readable from any debug
# console (including the USB gadget ttyGS0, which is not /dev/console).
#
# Rotate /tmp/app.log to /tmp/app.log.prev once it reaches 1 MiB on respawn so
# a crash loop cannot fill the /tmp tmpfs, then exec the binary directly so
# BusyBox init tracks its PID and delivers signals to it.

[ "$#" -gt 0 ] || exit 1

log=${WAT_APP_LOG:-/tmp/app.log}
max_bytes=${WAT_APP_LOG_MAX:-1048576}

if [ -f "$log" ]; then
	size=$(wc -c <"$log" 2>/dev/null || echo 0)
	size=$((size + 0))
	if [ "$size" -ge "$max_bytes" ]; then
		mv -f "$log" "${log}.prev"
	fi
fi

exec >>"$log" 2>&1
exec "$@"
