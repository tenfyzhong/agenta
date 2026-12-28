#!/bin/sh
case "$1" in
    claude|codex) ;;
    *) exit 1 ;;
esac
if [ -n "$AGENTA_TOKEN" ]; then
    exec "$2" hook "$1"
fi
printf '{}\n'
