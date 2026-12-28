#!/usr/bin/env bash
# wait-for-service.sh URL CONTAINER [SECONDS]
#
# Waits until URL answers with a 2xx three checks in a row. If CONTAINER
# exits while we wait (some images restart themselves on first boot, and
# CI runners sometimes kill a slow start), it is started once more. A second
# exit, a missing container or the time limit fails the step and prints the
# container log.
set -u
url=$1
name=$2
limit=${3:-300}

started=$(date +%s)
restarted=0
ok=0

logs() {
  echo "--- last lines of docker logs $name"
  docker logs "$name" 2>&1 | grep -iv 'password\|secret\|token' | tail -n "${LOG_LINES:-200}"
}

while :; do
  if curl -fs -o /dev/null --max-time 5 "$url"; then
    ok=$((ok + 1))
    if [ "$ok" -ge 3 ]; then
      echo "$name is up after $(($(date +%s) - started))s"
      exit 0
    fi
  else
    ok=0
  fi

  state=$(docker inspect -f '{{.State.Status}}' "$name" 2>/dev/null || echo missing)
  case "$state" in
    exited | dead)
      code=$(docker inspect -f '{{.State.ExitCode}}' "$name")
      if [ "$restarted" = 1 ]; then
        echo "::error::$name exited again during startup (code $code)"
        logs
        exit 1
      fi
      echo "::warning::$name exited during startup (code $code), starting it once more"
      logs
      docker start "$name" > /dev/null
      restarted=1
      ok=0
      ;;
    missing)
      echo "::error::no container named $name"
      exit 1
      ;;
  esac

  if [ $(($(date +%s) - started)) -ge "$limit" ]; then
    echo "::error::$name not ready after ${limit}s"
    logs
    exit 1
  fi
  sleep 2
done
