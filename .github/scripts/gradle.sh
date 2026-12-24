#!/usr/bin/env bash
# gradle.sh <arguments>: ./gradlew with them, and up to three times more when a run failed in buildSrc because the
# repositories answered that one of its artifacts is not there: configuring it (its plugins) or compiling it (its
# classpath). Maven Central and the plugin portal answer so now and then for files they serve (kotlin-stdlib 1.9.24
# in the 1.61.0 release, on 8b6b944 and on f5e227a; kotlin-gradle-plugin-api 2.0.21's jar on ae95651; each green on
# its next run). Such a failure comes in seconds, before the app's tasks run; the next run asks the repositories
# again (--refresh-dependencies) after a pause. Any other failure is the build's and is not retried.
set -o pipefail

log=$(mktemp)
./gradlew "$@" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}

# 429 is Maven Central's limit on the runner's address, and 30 s were not enough for it twice on 2026-12-24: the later
# pauses are longer. Each asks anew: Gradle keeps an answer that a file is not there
for pause in 30 120 300; do
  if [ "$status" -eq 0 ] || ! grep -qE "(configuring project|task|configuration) ':buildSrc[:']|buildSrc/build.gradle.kts" "$log" ||
    ! grep -qE "Could not (find|resolve) |was not found in any of the following sources" "$log"; then
    break
  fi
  echo "::warning::buildSrc's dependencies were not found in any repository: once more in $pause s, asking them again"
  sleep "$pause"
  ./gradlew --refresh-dependencies "$@" 2>&1 | tee "$log"
  status=${PIPESTATUS[0]}
done

rm -f "$log"
exit "$status"
