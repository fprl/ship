#!/bin/sh
echo "worker-start pid=$$"
sleep 2
echo "worker-failing pid=$$" >&2
exit 42
