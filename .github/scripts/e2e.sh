#!/bin/bash
# The app end to end on an emulator (ci.yml, job e2e), against the CI node: the invite opened as a link registers the
# device, the subscription brings the node's Hysteria2 profile, the VPN goes up through it, and a request of the
# emulator's reaches the runner's HTTP server from the node's address, where without the VPN, before and after, it
# comes from one of the runner's own (the emulator's network is the runner's sockets). Then a slipstream row: the VPN
# through the bundled client to the runner's slipstream server, whose VLESS stage (203.0.113.3) the request comes from.
# Last the root store: a Trojan profile to a TLS server whose certificate comes from a root installed on the emulator
# as its user's; refused under the Chrome list (the default), carried under the system's store.
# With E2E_FORM_A (a raycontrol with XHTTP form A, ci.yml): the node's row of form A after its REALITY's, the VPN
# through it: a public site answers, and a request to the runner's server reaches form A's Xray on the node, which
# refuses the documentation address by its rules (its log says so); the app's watchdog, on for this section alone
# (auto_switch), finds nothing wrong with form A in 120 s. The other steps run with the watchdog off: the node's group then has
# REALITY and form A beside Hysteria2, and the watchdog must not move them off Hysteria2.
# Then naive, which is Chromium of the library the APK carries: against rayd naive under the same root, a profile that
# names no root (refused: the root is the phone's user's, and naive follows no setting of the app's), then profiles
# that carry the root, over HTTP/2 and over QUIC.
# Arguments: the APK folder, the invite file, the server's log, the token it serves, the folder for what the emulator
# showed (a failure's artifact), the slipstream link, the root to install, the link of the profile under it, the
# folder of the naive links (h2.link, quic.link, quic-badpin.link, h2-cert.link, quic-cert.link, public.link, hello.link) and of Chrome's
# ClientHello
# (chrome-hello.hex, chrome-hello.source).
# Along the way the memory of the app's two processes at its phases (memory(), e2e-memory.py): a record in
# $5/memory, the table in the job's summary; never a failure.
set -u
pkg=io.niko
apk=$(ls "$1"/*-x86_64.apk 2>/dev/null | head -1)
[ -n "$apk" ] || { echo "::error::no signed x86_64 APK in $1"; ls "$1"; exit 1; }
invite=$(cat "$2")
weblog=$3
secret=$(cat "$4")
out=$5
slip_link=$(cat "$6")
user_root=$7
roots_link=$(cat "$8")
naive_links=$9
here=$(dirname "$0")
mkdir -p "$out"
# raycontrol-interop's addresses: the runner 203.0.113.1 (its server), the node .2
runner=203.0.113.1
node=203.0.113.2
# slipstream's VLESS stage (ci.yml)
slip_stage=203.0.113.3
# rayd naive behind its front (ci.yml)
naive_stage=203.0.113.5
port=8080
# ProxyEntity.TYPE_HYSTERIA, TYPE_VMESS (VLESS rows too), TYPE_TROJAN, TYPE_NAIVE
hysteria=15
vless=4
trojan=6
naive=9

# Memory: each process of the app at a phase of the run, as the phone counts it (dumpsys meminfo), as the kernel maps
# it (smaps by the region's name: Go's heap "[anon: Go: ...]", Chromium's "[anon:partition_alloc]", libgojni.so) and as
# Go sees it (the go-mem line of libcore's ForceGc, on a trim the shell sends). A row per process and phase in
# $memdir/summary.tsv; the table at the end. A record only: nothing here fails the run.
www=$(dirname "$4")
memdir="$out/memory"
mkdir -p "$memdir"
python3 -I "$here/e2e-memory.py" header > "$memdir/summary.tsv"
applog="/data/data/$pkg/cache/neko.log"
# the core's working directory, where ForceGc writes the Go heap's profile and the goroutines when asked (profiles=1:
# the file memprofile there, made once the app has made the directory)
nobackup="/data/data/$pkg/no_backup"
profiles=0
declare -A trimmed
# gomem PID TAG MODE: the process's go-mem line. go: on a trim the shell sends now (ForceGc: the line, then the Go
# heap's free memory back to the system). The shell takes a level below UI_HIDDEN only for a foreground process,
# each higher than the last: three per process. log: the last line there is (a trim the system sent: UI_HIDDEN on
# leaving the screen). Anything else, or none came: "-"
gomem() {
  local levels=(RUNNING_MODERATE RUNNING_LOW RUNNING_CRITICAL) n count said i line
  case "$3" in
    go)
      count=$(timeout 10 adb shell "grep -c 'go-mem $2 ' $applog" 2>/dev/null | tr -d '\r')
      n=${trimmed[$1]:-0}
      said=
      while [ "$n" -lt 3 ]; do
        said=$(timeout 10 adb shell am send-trim-memory "$1" "${levels[$n]}" 2>&1)
        n=$((n + 1))
        grep -qiE "error|exception" <<< "$said" || { said=sent; break; }
      done
      trimmed[$1]=$n
      [ "$said" = sent ] || { echo -; return; }
      for i in $(seq 10); do
        sleep 1
        [ "$(timeout 10 adb shell "grep -c 'go-mem $2 ' $applog" 2>/dev/null | tr -d '\r')" != "${count:-0}" ] && break
      done
      ;;
    log) ;;
    *) echo -; return ;;
  esac
  line=$(timeout 10 adb shell "grep 'go-mem $2 ' $applog" 2>/dev/null | tr -d '\r' | tail -n 1)
  echo "${line:--}"
}
# memory PHASE [UI_MODE [BG_MODE]]: a row for each process (gomem's MODE, "-" by default). dumpsys and smaps first: a
# trim gives the Go heap's free memory back, which the next phase starts from
memory() {
  local phase=$1 proc tag pid mode go
  for proc in "$pkg" "$pkg:bg"; do
    if [ "$proc" = "$pkg" ]; then tag=ui; mode=${2:--}; else tag=bg; mode=${3:--}; fi
    pid=$(timeout 10 adb shell pidof "$proc" 2>/dev/null | tr -d '\r' | awk '{print $1}')
    if [ -z "$pid" ]; then
      python3 -I "$here/e2e-memory.py" row "$phase" "$tag" "$memdir/none" - >> "$memdir/summary.tsv"
      continue
    fi
    timeout 30 adb shell dumpsys meminfo "$pid" > "$memdir/$phase-$tag.meminfo" 2>&1
    timeout 60 adb shell cat "/proc/$pid/smaps" > "$memdir/$phase-$tag.smaps" 2> /dev/null
    timeout 10 adb shell cat "/proc/$pid/smaps_rollup" > "$memdir/$phase-$tag.rollup" 2> /dev/null
    go=$(gomem "$pid" "$tag" "$mode")
    python3 -I "$here/e2e-memory.py" row "$phase" "$tag" "$memdir/$phase-$tag" "$go" >> "$memdir/summary.tsv"
    # what keeps that heap: the profiles ForceGc wrote before its line (libcore memstats.go), on the phone taken away
    # once pulled, so none is ever a phase's before
    if [ "$mode" = go ] && [ "$go" != - ] && [ "$profiles" = 1 ]; then
      timeout 20 adb pull "$nobackup/heap-$tag.pb.gz" "$memdir/$phase-$tag.heap.pb.gz" > /dev/null 2>&1
      timeout 20 adb pull "$nobackup/goroutines-$tag.txt" "$memdir/$phase-$tag.goroutines.txt" > /dev/null 2>&1
      timeout 10 adb shell rm -f "$nobackup/heap-$tag.pb.gz" "$nobackup/goroutines-$tag.txt" > /dev/null 2>&1
    fi
    gzip -f "$memdir/$phase-$tag.smaps" 2> /dev/null
  done
  echo "memory, $phase (KB, PSS):" $(awk -F'\t' -v p="$phase" '$1 == p {printf "%s %s ", $2, $4}' "$memdir/summary.tsv")
}
# load KIND SECONDS: four transfers at once through the VPN, in the background, for SECONDS (the emulator's own
# timeout). down: a file of the runner's server. up: to a sink of the runner's that reads slowly, an outbound slower
# than the phone: what the apps send waits in the core, unread in its TUN stack. loads: their jobs, for wait
head -c $((32 << 20)) /dev/urandom > "$www/big.bin"
sinkport=18448
python3 -I -c '
import socket, sys, threading, time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind((sys.argv[1], int(sys.argv[2])))
s.listen(16)
def slow(c):
    with c:
        while c.recv(16384):
            time.sleep(0.1)
while True:
    c, _ = s.accept()
    threading.Thread(target=slow, args=(c,), daemon=True).start()
' "$runner" "$sinkport" > /dev/null 2>&1 &
sink=$!
loads=()
load() {
  local i
  loads=()
  for i in 1 2 3 4; do
    if [ "$1" = up ]; then
      timeout $(($2 + 30)) adb shell "timeout $2 nc -w 10 $runner $sinkport < /dev/zero" > /dev/null 2>&1 &
    else
      timeout $(($2 + 30)) adb shell "timeout $2 sh -c \"(printf 'GET /big.bin?load-$i HTTP/1.0\r\n\r\n'; sleep $2) | nc -w 10 $runner $port > /dev/null\"" \
        > /dev/null 2>&1 &
    fi
    loads+=($!)
  done
}
# tap_on TEXT: taps the node whose text or content-desc is TEXT (starts with it, when TEXT ends in *), or whose
# resource-id ends in it, waiting for it
tap_on() {
  local i xy
  for i in $(seq 10); do
    timeout 30 adb shell uiautomator dump /sdcard/ui.xml > /dev/null 2>&1
    timeout 30 adb pull /sdcard/ui.xml "$out/ui.xml" > /dev/null 2>&1
    xy=$(python3 -I "$here/e2e-memory.py" tap "$out/ui.xml" "$1")
    # shellcheck disable=SC2086 # x and y
    [ -n "$xy" ] && timeout 20 adb shell input tap $xy && return 0
    sleep 2
  done
  return 1
}

finish() {
  timeout 30 adb exec-out screencap -p > "$out/screen.png" 2>/dev/null
  timeout 60 adb logcat -d > "$out/logcat.txt" 2>/dev/null
  timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko.log" > /dev/null 2>&1
  { timeout 20 adb shell ip addr; timeout 20 adb shell ip rule; timeout 30 adb shell dumpsys connectivity;
    timeout 20 adb shell ps -A -o PID,USER,ARGS; } > "$out/network.txt" 2>&1
  status=$1
  kill "$sink" 2> /dev/null
  if [ "$(wc -l < "$memdir/summary.tsv" 2> /dev/null || echo 0)" -gt 1 ]; then
    echo "--- the app's memory by phase (KB; $memdir)"
    python3 -I "$here/e2e-memory.py" table "$memdir/summary.tsv" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
  fi
  if grep -E "FATAL EXCEPTION|ANR in $pkg" -A 20 "$out/logcat.txt" | grep -B2 -A20 "$pkg"; then
    echo "::error::the app crashed or did not answer"; status=1
  fi
  echo "--- the app's warnings and errors"
  grep -E '^[0-9-]+ [0-9:.]+ +[0-9]+ +[0-9]+ [WEF] ' "$out/logcat.txt" | grep -iE "$pkg|niko|libcore|sing-box" | tail -n 60
  if [ "$status" != 0 ] && [ -s "$out/neko.log" ]; then
    echo "--- the core's log (its end)"
    tail -n 80 "$out/neko.log"
  fi
  exit "$status"
}
fail() { echo "::error::$*"; finish 1; }

# fetch TAG [WAIT]: the emulator asks the runner's server for its token, the request marked with TAG, its side open WAIT
# seconds (3 by default). from: the address the server saw it from (empty when it did not come); carried: whether the
# answer carried the token; last: what nc said
fetch() {
  local body wait=${2:-3}
  # the request's side stays open until the answer has come: a Hysteria2 stream closes whole on a half-close (sing-
  # quic's clientConn has no CloseWrite), and nc would half-close at the end of its input
  body=$(timeout 60 adb shell "(printf 'GET /e2e?$1 HTTP/1.0\r\n\r\n'; sleep $wait) | nc -w 20 -q 2 $runner $port" 2>&1 | tr -d '\r')
  sleep 1
  from=$(grep -F "\"GET /e2e?$1 " "$weblog" | head -1 | cut -d' ' -f1)
  carried=no
  if grep -qF "$secret" <<< "$body"; then carried=yes; fi
  last=$(head -c 300 <<< "$body")
}

# the ID of the first profile of type $1 in the app's database (with "last" as $2, of the newest), empty while there
# is none
profile() {
  rm -rf "$out/db" && mkdir -p "$out/db"
  for f in sager_net.db sager_net.db-wal sager_net.db-shm; do
    timeout 30 adb pull "/data/data/$pkg/databases/$f" "$out/db/$f" > /dev/null 2>&1
  done
  # shellcheck disable=SC2086 # the optional word
  python3 -I "$here/e2e-profile.py" "$out/db/sager_net.db" "$1" ${2:-}
}

# tap TEXT: taps the positive button of the dialog that shows TEXT, waiting a minute for it
tap() {
  for i in $(seq 30); do
    timeout 30 adb shell uiautomator dump /sdcard/ui.xml > /dev/null 2>&1
    timeout 30 adb pull /sdcard/ui.xml "$out/ui.xml" > /dev/null 2>&1
    xy=$(python3 -I "$here/ui-button.py" "$out/ui.xml" "$1")
    if [ -n "$xy" ]; then
      # shellcheck disable=SC2086 # x and y
      timeout 20 adb shell input tap $xy && return 0
    fi
    sleep 2
  done
  return 1
}

echo "== root (the app's database, its components that are not exported)"
# adbd restarts as root, and on some runs the emulator is not seen again (twice on 2026-12-24): adb's server is then
# started anew and asked once more, before the run is given up
rooted=0
for try in 1 2 3; do
  timeout 30 adb root || echo "adb root: $?"
  for i in $(seq 20); do
    [ "$(timeout 5 adb shell id -u 2>/dev/null | tr -d '\r')" = 0 ] && { rooted=1; break 2; }
    sleep 1
  done
  echo "no root yet, try $try:"; timeout 10 adb devices -l
  timeout 10 adb kill-server; timeout 20 adb start-server
done
timeout 60 adb wait-for-device || fail "the emulator did not come back after adb root"
[ "$rooted" = 1 ] || fail "no root on the emulator"

echo "== install $apk"
timeout 180 adb install -r -g "$apk" || fail "the APK did not install"
# the VPN's consent, as the user's tap on the system's dialog gives it
timeout 20 adb shell appops set "$pkg" ACTIVATE_VPN allow || fail "appops ACTIVATE_VPN"
adb logcat -c

echo "== the runner's server, directly"
# the emulator's network comes up a little after the boot
for i in $(seq 20); do
  fetch "direct-$i-$RANDOM"
  [ -n "$from" ] && [ "$carried" = yes ] && break
  sleep 3
done
[ -n "$from" ] && [ "$from" != "$node" ] && [ "$carried" = yes ] ||
  fail "the emulator's own request: from '${from:-nowhere}', token $carried, want the runner's own (nc said: $last)"
echo "directly: the runner's server saw the request from $from"

echo "== the invite, opened as a link"
timeout 60 adb shell "am start -W -n $pkg/$pkg.ui.MainActivity -a android.intent.action.VIEW -d '$invite'" > /dev/null ||
  fail "the invite did not open the app"
tap "raycontrol node" || fail "no question to import the invite on the screen"

echo "== registration and the subscription"
id=
for i in $(seq 45); do
  id=$(profile "$hysteria")
  [ -n "$id" ] && break
  sleep 2
done
[ -n "$id" ] || fail "no Hysteria2 profile from the node after 90 s"
echo "the node's Hysteria2 profile: $id"
hy2=$id
# the file that asks the core for its memory profiles, the app's own and labelled as its directory: the app only looks
# whether it is there. Without it the run goes on, its memory without the profiles
if timeout 20 adb shell "[ -d $nobackup ] && touch $nobackup/memprofile" 2> /dev/null; then
  profiles=1
  timeout 20 adb shell "chown \$(stat -c %u:%g $nobackup) $nobackup/memprofile; chcon \$(stat -c %C $nobackup) $nobackup/memprofile" > /dev/null 2>&1
else
  echo "no memprofile file: the memory phases go without the Go heap's profiles"
fi
memory ui-start go go

# auto_switch ON|OFF: the app stopped, the setting raycontrolAutoSwitch written (configuration.db, KeyValuePair, a
# boolean: valueType 1, one byte). With form A the node's group has REALITY and form A beside Hysteria2, and the
# app's watchdog (RayWatchdog, on by default) could move the VPN off Hysteria2 to one of them in the steps that kill
# Hysteria2's path on purpose; their Xray refuses the runner's address, and those steps would fail by timing. So the
# watchdog is off for the steps of Hysteria2 and on for form A's alone, where it must stay on form A
auto_switch() {
  local byte=00
  [ "$1" = on ] && byte=01
  timeout 20 adb shell am force-stop "$pkg"
  timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('raycontrolAutoSwitch', 1, X'$byte');\"" ||
    fail "raycontrolAutoSwitch not set $1"
  echo "the app's watchdog may switch profiles: $1"
}

echo "== the core's log at debug (a failure's artifact)"
# the app stopped first: its settings are Room's KeyValuePair in configuration.db, the log level a string
timeout 20 adb shell am force-stop "$pkg"
if timeout 20 adb shell "command -v sqlite3" > /dev/null 2>&1; then
  timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('logLevel', 5, CAST('3' AS BLOB));\"" ||
    echo "the log level not set: the core logs at its default"
  if [ -n "${E2E_FORM_A:-}" ]; then auto_switch off; fi
else
  echo "no sqlite3 on the emulator: the core logs at its default level"
  if [ -n "${E2E_FORM_A:-}" ]; then fail "no sqlite3 on the emulator: the watchdog cannot be kept off the node's other rows"; fi
fi

echo "== the VPN through it"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
  fail "the quick toggle did not start"
for i in $(seq 20); do
  fetch "vpn-$i-$RANDOM"
  [ "$from" = "$node" ] && [ "$carried" = yes ] && break
  sleep 3
done
[ "$from" = "$node" ] && [ "$carried" = yes ] ||
  fail "through the VPN: from '${from:-nowhere}', token $carried, want the node's $node (nc said: $last)"
echo "through the tunnel: the runner's server saw the request from $from"
# spa-v3: the CI node (-host an address, behind its perimeter) takes v3, and the core knocks it so; a v3 the
# perimeter refused would be hidden by the fallback to v2 (spa-v3 §6 p. 3), which must not happen here
timeout 30 adb pull "$applog" "$out/neko-spa.log" > /dev/null 2>&1
if grep -q "SPA v3 did not open" "$out/neko-spa.log" 2>/dev/null; then
  grep "SPA v" "$out/neko-spa.log" | tail -n 10
  fail "the node's perimeter did not open for SPA v3: the core fell back to v2"
fi
# the knock's own debug line (protocol/knock spa2.go): "SPA v3 to <address> port <n>", "SPA v3 over tls to ..."
v3=$(grep -cE "SPA v3 (to|over) " "$out/neko-spa.log" 2>/dev/null)
echo "SPA v3 knocks in the core's log: ${v3:-0}"
[ "${v3:-0}" -gt 0 ] || echo "::warning::no SPA v3 knock in the core's log (does the node's subscription carry spa.versions?)"

echo "== memory: the VPN through Hysteria2, idle, under load (down, then up to a slow sink) and after it"
sleep 10
memory vpn-idle - go
load down 25
sleep 12
memory vpn-down-load
wait "${loads[@]}" 2> /dev/null
load up 25
sleep 15
memory vpn-up-load
wait "${loads[@]}" 2> /dev/null
sleep 20
# as the load left it, nothing asked of the Go heap; then two and a half minutes of quiet with the VPN still up: what
# the runtime gives back by itself (its collections every two minutes at least, its scavenger), the trim after it.
# After-load measured with a trim at once had live data barely above idle (8.2 MB against 6.6) and the rest garbage
# and idle pages: the question left is whether they go without the system's trim
memory vpn-after-load
# #148, the keepalive's cost: what passes between the phone and the node meanwhile, both ways, captured on the
# runner's bridge to it (rc-net; the phone's side is the runner's 203.0.113.1, so the node's own traffic to the
# internet stays out): QUIC's PINGs (the app asks 25 s of a node's Hysteria2, quic-go pings at most every half of the
# idle time both sides agree on, and the node may ping on its own) against what the system sends itself
bridge=$(ip -o -4 addr show 2> /dev/null | awk '$4 ~ /^203\.0\.113\.1\// {print $2; exit}')
capture=
if [ -n "$bridge" ] && command -v tcpdump > /dev/null; then
  sudo timeout 150 tcpdump -i "$bridge" -nn -tt -q 'udp and host 203.0.113.1 and host 203.0.113.2' \
    > "$memdir/quiet-udp.txt" 2> /dev/null &
  capture=$!
fi
sleep 150
if [ -n "$capture" ]; then
  wait "$capture" 2> /dev/null
  python3 -I "$here/e2e-keepalive.py" "$memdir/quiet-udp.txt" 150 203.0.113.2 || true
else
  echo "keepalive: no capture (bridge '${bridge:-none}', tcpdump $(command -v tcpdump || echo missing))"
fi
memory vpn-quiet - go

echo "== Hysteria2 when the node forgets the connection: niko-server restarted, then a path gone dead"
# recover TAG: fetch until the token comes from the node, two minutes at most; took: the seconds it took, empty: never
recover() {
  local start=$SECONDS
  took=
  while [ $((SECONDS - start)) -lt 120 ]; do
    fetch "$1-$((SECONDS - start))"
    if [ "$carried" = yes ] && [ "$from" = "$node" ]; then
      took=$((SECONDS - start))
      return
    fi
  done
}
# the node's niko-server restarted (rayd -supervise starts it again): the client's next packet on the connection it
# forgot gets a stateless reset under a key that outlives the process, salamander's too (niko-server v0.18.4), and the
# core dials a new one at once; before, the client waited out its 60 s idle timeout
recover hy2-before
[ -n "$took" ] || fail "no request through the node before the restart (nc said: $last)"
# the node has no procps: the backend found in /proc, `niko-server backend` (the front is niko-server too; hy2o is the
# node's one service with a backend here)
hy2o_pid() {
  docker exec rc-node sh -c 'for p in /proc/[0-9]*; do
    [ "$(cat "$p/comm" 2> /dev/null)" = niko-server ] && tr "\0" " " < "$p/cmdline" | grep -q " backend " && echo "${p#/proc/}"
  done' | head -1
}
old_pid=$(hy2o_pid)
[ -n "$old_pid" ] || fail "no niko-server of hy2o on the node to restart"
docker exec rc-node sh -c "kill $old_pid" || fail "niko-server of hy2o (pid $old_pid) not stopped"
for i in $(seq 150); do
  new_pid=$(hy2o_pid)
  [ -n "$new_pid" ] && [ "$new_pid" != "$old_pid" ] && docker exec rc-node test -S /run/niko/hy2o/stats.sock && break
  sleep 0.2
done
[ -n "$new_pid" ] && [ "$new_pid" != "$old_pid" ] || fail "rayd did not start hy2o's niko-server again in 30 s"
echo "niko-server of hy2o restarted: pid $old_pid, then $new_pid"
sleep 2
recover hy2-restart
[ -n "$took" ] || fail "nothing through the node in two minutes after niko-server's restart (nc said: $last)"
echo "after niko-server's restart: through the node again in $took s"
# a reset comes at the first packet; the dead path's check (core 024d4b0) would take 10-20 s, the idle timeout 60 s
if [ "$took" -gt 30 ]; then
  fail "after niko-server's restart the node answered again only in $took s: no stateless reset, nor the dead path's close"
elif [ "$took" -gt 8 ]; then
  echo "::warning::after niko-server's restart the node answered again in $took s: no stateless reset came"
fi
# the path of the connection gone dead, as when the node's conntrack entry or the NAT's binding is lost while the phone
# sleeps: the node's packets to the client's port of it dropped on the runner, which the emulator's sockets are on. A
# request then goes unanswered; the core closes the connection within 10-20 s of sending into it and dials a new one,
# from another port (before 4d626b6 it waited out the idle timeout, 60 s)
bridge=$(ip -o -4 addr show 2> /dev/null | awk '$4 ~ /^203\.0\.113\.1\// {print $2; exit}')
client_port=
if [ -n "$bridge" ] && command -v tcpdump > /dev/null; then
  sudo timeout 20 tcpdump -i "$bridge" -nn -q -c 1 'udp and src host 203.0.113.1 and dst host 203.0.113.2' \
    > "$memdir/dead-path-port.txt" 2> /dev/null &
  capture=$!
  fetch hy2-port
  wait "$capture" 2> /dev/null
  client_port=$(sed -n 's/.* 203\.0\.113\.1\.\([0-9]*\) > 203\.0\.113\.2\..*/\1/p' "$memdir/dead-path-port.txt" | head -1)
fi
if [ -z "$client_port" ]; then
  echo "::warning::the dead path not checked: no port of the client's connection seen (bridge '${bridge:-none}')"
else
  sudo iptables -I INPUT -p udp -s 203.0.113.2 -d 203.0.113.1 --dport "$client_port" -j DROP
  recover hy2-dead
  sudo iptables -D INPUT -p udp -s 203.0.113.2 -d 203.0.113.1 --dport "$client_port" -j DROP
  [ -n "$took" ] || fail "nothing through the node in two minutes with the connection's path dead (nc said: $last)"
  echo "the connection's path dead (the node's packets to port $client_port dropped): through the node again in $took s"
  [ "$took" -le 45 ] || fail "with the connection's path dead the node answered again only in $took s: the idle timeout, not the dead path's close"
fi

echo "== Private DNS with the VPN on: each mode, then strict across a restart of the core"
# resolved NAME: the address ping got for NAME through the system's resolver (what every app gets), empty: none
resolved() {
  timeout 15 adb shell "ping -c 1 -W 3 $1" 2>&1 | tr -d '\r' | sed -n 's/^PING [^ ]* (\([^)]*\)).*/\1/p' | head -1
}
# the VPN's network in ConnectivityService (network{N}): a restart of the core may keep it, a handover in place;
# and its interface's index, new with each tun the service makes
vpn_net() {
  echo "$(timeout 30 adb shell dumpsys connectivity 2>/dev/null | tr -d '\r' | grep -m1 'ni{VPN' | grep -oE 'network\{[0-9]+\}' | head -1)" \
    "$(timeout 20 adb shell ip -o link 2>/dev/null | tr -d '\r' | grep -oE '^[0-9]+: tun[0-9]+' | head -1)"
}
# wait_resolved NAME TRIES: resolved, tried every 5 s; took: the seconds it took
wait_resolved() {
  got=
  took=0
  for i in $(seq "$2"); do
    sleep 5
    took=$((i * 5))
    got=$(resolved "$1")
    [ -n "$got" ] && break
  done
}
# pdns MODE NAME [HOST]: the mode set (HOST for hostname), then a real name not asked before (the resolver's cache)
pdns() {
  timeout 20 adb shell settings put global private_dns_mode "$1"
  [ -n "${3:-}" ] && timeout 20 adb shell settings put global private_dns_specifier "$3"
  wait_resolved "$2" 6
  echo "private DNS $1${3:+ $3}: $2 resolves to '${got:-nothing}'"
  { echo "=== $1 ${3:-} $2"; timeout 30 adb shell dumpsys dnsresolver; } >> "$out/dnsresolver.txt" 2>&1
  [ -n "$got" ] || fail "private DNS $1${3:+ $3} with the VPN on: $2 not resolved (the system's resolver, every app's)"
}
pdns off example.com
pdns opportunistic example.org
# dns.quad9.net is a name of the remote DNS (the default's second server): the core resolves it for real. Any other
# host gets FakeDNS's address
pdns hostname example.net dns.quad9.net
pdns hostname www.iana.org one.one.one.one
# the core restarted (a profile's change does it), now with the strict host in its config: the host resolved for
# real (above FakeDNS), and where the VPN's network stays (a handover in place) the system keeps the address it had
net_before=$(vpn_net)
timeout 20 adb shell am broadcast -a "$pkg.RELOAD" -p "$pkg" --ez "$pkg.extra.FORCE" true > /dev/null
sleep 3
for i in $(seq 20); do
  fetch "reload-$i-$RANDOM"
  [ "$from" = "$node" ] && [ "$carried" = yes ] && break
  sleep 3
done
[ "$from" = "$node" ] && [ "$carried" = yes ] ||
  fail "after a restart of the core: from '${from:-nowhere}', token $carried, want the node's $node (nc said: $last)"
net_after=$(vpn_net)
echo "the core restarted: the tunnel from $from, the VPN's network ${net_before:-?} then $net_after"
wait_resolved github.com 12
echo "private DNS hostname one.one.one.one after the restart: github.com resolves to '${got:-nothing}' (${took} s)"
{ echo "=== after the restart"; timeout 30 adb shell dumpsys dnsresolver; } >> "$out/dnsresolver.txt" 2>&1
[ -n "$got" ] || fail "private DNS hostname one.one.one.one after a restart of the core: github.com not resolved"
# the addresses the system has for the host on the VPN's network: on a new network resolved again, through the
# restarted core, whose config has the host: real ones, not FakeDNS's (198.18.0.0/15). Where the network stayed (a
# handover in place) the system keeps what the core before gave it, and store_fakeip is what keeps it working
netid=$(grep -oE 'network\{[0-9]+\}' <<< "$net_after" | grep -oE '[0-9]+')
id_before=$(grep -oE 'network\{[0-9]+\}' <<< "$net_before" | grep -oE '[0-9]+')
servers=$(timeout 30 adb shell dumpsys dnsresolver 2>/dev/null | tr -d '\r' |
  awk -v id="${netid:-none}" '/NetId: /{on = ($0 ~ ("NetId: " id "$"))} on && /name\{one\.one\.one\.one\}/')
echo "the VPN's network $netid, its Private DNS servers:"
echo "${servers:-  (none listed)}"
if [ -n "$netid" ] && [ "$netid" != "$id_before" ] && grep -qE '(^|[^0-9.])198\.1[89]\.' <<< "$servers"; then
  fail "the strict Private DNS host has FakeDNS's address on the VPN's new network after a restart of the core"
fi
[ -n "$servers" ] || echo "::warning::no Private DNS servers of the VPN's network in dumpsys dnsresolver (its format?)"
timeout 20 adb shell settings put global private_dns_mode off
timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-pdns.log" > /dev/null 2>&1
grep -E ":853|missing fakeip|one\.one\.one\.one" "$out/neko-pdns.log" | tail -n 30

echo "== FakeDNS's names in the core's cache file: there while the VPN runs, gone once it stops"
canary="niko-e2e-$RANDOM$RANDOM.example.com"
# tried for a while: Private DNS was just turned off, and the system's resolver takes a moment to follow
wait_resolved "$canary" 6
echo "a name of its own: $canary resolves to '${got:-nothing}' (${took} s)"
# in_cache: yes or no, whether the cache file pulled holds the name; nofile when none came
in_cache() {
  rm -f "$out/cache.db"
  timeout 30 adb pull "/data/data/$pkg/no_backup/cache.db" "$out/cache.db" > /dev/null 2>&1
  if [ ! -s "$out/cache.db" ]; then echo nofile; elif grep -qaF "$canary" "$out/cache.db"; then echo yes; else echo no; fi
}
cached=no
for i in $(seq 5); do
  cached=$(in_cache)
  [ "$cached" = yes ] && break
  sleep 2
done
[ "$cached" = yes ] || fail "FakeDNS's name $canary not in the core's cache file while the VPN runs ($cached): store_fakeip"

echo "== the VPN down again"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null || fail "the quick toggle did not stop"
for i in $(seq 10); do
  fetch "after-$i-$RANDOM"
  [ -n "$from" ] && [ "$from" != "$node" ] && [ "$carried" = yes ] && break
  sleep 3
done
[ -n "$from" ] && [ "$from" != "$node" ] && [ "$carried" = yes ] ||
  fail "after the VPN: from '${from:-nowhere}', token $carried, want the runner's own (nc said: $last)"
for i in $(seq 10); do
  cached=$(in_cache)
  [ "$cached" = no ] && break
  sleep 2
done
[ "$cached" = no ] || fail "after the VPN stopped, FakeDNS's name $canary in the core's cache file ($cached)"
echo "the VPN stopped: $canary is out of the core's cache file"
memory vpn-off - go

if [ -n "${E2E_FORM_A:-}" ]; then
  echo "== XHTTP form A: the node's row after its REALITY, the VPN through it"
  # the app asked with the word xhttp: the node's row of form A (stream-one over REALITY) is in the node's group,
  # after REALITY's (xhttp-a-v1 §12.3)
  rm -rf "$out/db" && mkdir -p "$out/db"
  for f in sager_net.db sager_net.db-wal sager_net.db-shm; do
    timeout 30 adb pull "/data/data/$pkg/databases/$f" "$out/db/$f" > /dev/null 2>&1
  done
  read -r form_a form_a_order reality_order <<< "$(python3 -I "$here/e2e-profile.py" "$out/db/sager_net.db" "$vless" form-a)"
  [ -n "${form_a:-}" ] || fail "no row of XHTTP form A from the node (the app says xhttp in X-Raycontrol-Features)"
  [ "$reality_order" != - ] && [ "$form_a_order" -gt "$reality_order" ] ||
    fail "form A's row (order $form_a_order) not after REALITY's (order $reality_order)"
  echo "form A's row: $form_a, order $form_a_order, after REALITY's $reality_order"
  # the app's watchdog on for this section: it leaves a profile that does not work for one that does, and must not
  # find form A failing. The core's log so far kept as an artifact and removed (the app stopped), so that every line
  # of the watchdog in it below is of this section
  timeout 30 adb pull "$applog" "$out/neko-before-forma.log" > /dev/null 2>&1
  auto_switch on
  timeout 20 adb shell "rm -f /data/data/$pkg/cache/neko.log"
  started=$(date +%s)
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$form_a" > /dev/null ||
    fail "the quick toggle did not start (form A)"
  # a public site through it (the node's Xray resolves its name)
  said=
  for i in $(seq 20); do
    said=$(timeout 60 adb shell "(printf 'GET /generate_204 HTTP/1.0\r\nHost: www.gstatic.com\r\n\r\n'; sleep 3) | nc -w 20 -q 2 www.gstatic.com 80" 2>&1 | tr -d '\r' | head -1)
    grep -q " 204" <<< "$said" && break
    sleep 3
  done
  grep -q " 204" <<< "$said" || fail "through form A: no answer of a public site (nc said: ${said:-nothing})"
  echo "through form A: www.gstatic.com said $said"
  # the runner's server through it: form A's Xray on the node takes the request and refuses the runner's address
  # by its final rules (a documentation address), and says so in its log: the request went through form A's own
  # process, not around it; the runner's server sees nothing
  blocked() {
    docker exec rc-node grep -c "^niko-$E2E_FORM_A.service: .*blocked by a finalrule: tcp:$runner:$port" /var/log/rayd.log
  }
  before=$(blocked)
  fetch "forma-$RANDOM"
  sleep 2
  after=$(blocked)
  [ -z "$from" ] || fail "through form A the runner's server saw the request from $from"
  [ "${after:-0}" -gt "${before:-0}" ] ||
    fail "through form A: the node's form A Xray did not take the request to the runner ($before, then $after lines)"
  echo "through form A: the node's form A Xray took the request and refused the runner's address, as its rules say"
  # the VPN stays on form A 120 s at least: the watchdog's first check comes 15 to 30 s after the network's first
  # report (RayWatchdog's poke), a URL test of up to 5 s, 15 s to the second check, then a fetch of the subscription
  # and a failover through test cores: a switch may come 50 to 80 s in, and a check that passes logs nothing
  wait_s=$((started + 120 - $(date +%s)))
  [ "$wait_s" -le 0 ] || sleep "$wait_s"
  timeout 30 adb pull "$applog" "$out/neko-forma.log" > /dev/null 2>&1
  said=$(grep -aE "RayWatchdog.*(the profile does not work|switching)" "$out/neko-forma.log" 2> /dev/null | tail -2)
  [ -z "$said" ] || fail "form A: the app's watchdog found it failing: $said"
  echo "form A: $(( $(date +%s) - started )) s on it, the watchdog found nothing wrong"
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null || fail "the quick toggle did not stop (form A)"
  for i in $(seq 10); do
    fetch "after-forma-$i-$RANDOM"
    [ -n "$from" ] && [ "$from" != "$node" ] && [ "$carried" = yes ] && break
    sleep 3
  done
  [ -n "$from" ] && [ "$carried" = yes ] || fail "after form A: from '${from:-nowhere}', token $carried"
  # the later steps go through Hysteria2 again, with the watchdog off as before
  auto_switch off
fi

echo "== slipstream: the link, the VPN through the bundled client"
timeout 60 adb shell "am start -W -n $pkg/$pkg.ui.MainActivity -a android.intent.action.VIEW -d '$slip_link'" > /dev/null ||
  fail "the slipstream link did not open the app"
tap "Import profile" || fail "no question to import the slipstream link on the screen"
id=
for i in $(seq 20); do
  # the newest: the node's REALITY and form A rows are VLESS too
  id=$(profile "$vless" last)
  [ -n "$id" ] && break
  sleep 2
done
[ -n "$id" ] || fail "no VLESS profile from the slipstream link"
echo "the slipstream profile: $id"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
  fail "the quick toggle did not start (slipstream)"
# the client's handshake goes through DNS, and the tunnel is shared with the emulator's own traffic (Play services
# and the like): a longer wait for each answer
for i in $(seq 20); do
  fetch "slip-$i-$RANDOM" 15
  [ "$from" = "$slip_stage" ] && [ "$carried" = yes ] && break
  sleep 3
done
timeout 20 adb shell "ps -A -o PID,USER,ARGS | grep [l]ibslipstream" || echo "no slipstream client process"
[ "$from" = "$slip_stage" ] && [ "$carried" = yes ] ||
  fail "through slipstream: from '${from:-nowhere}', token $carried, want its stage $slip_stage (nc said: $last)"
echo "through slipstream: the runner's server saw the request from $from"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null || fail "the quick toggle did not stop (slipstream)"
for i in $(seq 10); do
  fetch "after-slip-$i-$RANDOM"
  [ -n "$from" ] && [ "$from" != "$slip_stage" ] && break
  sleep 3
done

echo "== the root store: a root the phone's user installed, under the Chrome list and under the system's store"
# the user's store as Android keeps it (Settings, Install a certificate, CA certificate): a file named by the
# subject's old hash. The app is stopped: its next process reads the store anew
timeout 20 adb shell am force-stop "$pkg"
# the core's log from here on is this profile's: what it said before is the profiles' before
timeout 20 adb shell "rm -f /data/data/$pkg/cache/neko.log"
hash=$(openssl x509 -in "$user_root" -noout -subject_hash_old) || fail "the root's subject hash"
added=/data/misc/user/0/cacerts-added
timeout 20 adb shell "mkdir -p $added" || fail "the user's root store: no folder"
timeout 30 adb push "$user_root" "$added/$hash.0" > /dev/null || fail "the user's root store: the root not written"
timeout 20 adb shell "chown -R system:system $added && chmod 755 $added && chmod 644 $added/$hash.0 && restorecon -R /data/misc/user/0" ||
  fail "the user's root store: its owner and mode"
timeout 60 adb shell "am start -W -n $pkg/$pkg.ui.MainActivity -a android.intent.action.VIEW -d '$roots_link'" > /dev/null ||
  fail "the link of the profile under the root did not open the app"
tap "Import profile" || fail "no question to import the profile under the root on the screen"
id=
for i in $(seq 20); do
  id=$(profile "$trojan")
  [ -n "$id" ] && break
  sleep 2
done
[ -n "$id" ] || fail "no Trojan profile from the link"
echo "the profile under the root: $id"
# the Chrome list, the app's default: the root on the phone opens nothing, and the core says whose fault it is
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
  fail "the quick toggle did not start (the Chrome list)"
# a request that went nowhere with the VPN up (one before it is up comes from the runner's own address), and the
# core's word for why, about this server
refused=no
for i in $(seq 10); do
  fetch "roots-chrome-$i-$RANDOM"
  [ "$from" = "$slip_stage" ] &&
    fail "under the Chrome list a certificate from a root the phone's user installed was taken: the request came from $from"
  timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-roots.log" > /dev/null 2>&1
  if [ -z "$from" ] && grep -q "unknown authority" "$out/neko-roots.log" 2> /dev/null; then refused=yes; break; fi
  sleep 3
done
[ "$refused" = yes ] ||
  fail "under the Chrome list: no request lost to an unknown authority (the last from '${from:-nowhere}', nc said: $last)"
echo "the Chrome list: the request went nowhere, and the core's log says, $(grep -c 'unknown authority' "$out/neko-roots.log") times:"
grep -m1 "unknown authority" "$out/neko-roots.log" | cut -c1-400
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null || fail "the quick toggle did not stop (the Chrome list)"
sleep 3
# the system's store: the setting as the app keeps it (configuration.db, a string), the app stopped first
timeout 20 adb shell am force-stop "$pkg"
timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('rootStore', 5, CAST('system' AS BLOB));\"" ||
  fail "the root store setting not written (sqlite3 on the emulator)"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
  fail "the quick toggle did not start (the system's store)"
for i in $(seq 20); do
  fetch "roots-system-$i-$RANDOM"
  [ "$from" = "$slip_stage" ] && [ "$carried" = yes ] && break
  sleep 3
done
[ "$from" = "$slip_stage" ] && [ "$carried" = yes ] ||
  fail "under the system's store, the root installed: from '${from:-nowhere}', token $carried, want the stage $slip_stage (nc said: $last)"
echo "the system's store: the runner's server saw the request from $from"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null || fail "the quick toggle did not stop (the system's store)"

echo "== naive, the Chromium of the app's library: the roots it takes, then HTTP/2 and QUIC with the profile's own root"
# imported LINK AFTER: the naive link opened and its import confirmed; id: the profile it made, newer than AFTER
imported() {
  timeout 60 adb shell "am start -W -n $pkg/$pkg.ui.MainActivity -a android.intent.action.VIEW -d '$1'" > /dev/null || return 1
  tap "Import profile" || return 1
  id=
  for i in $(seq 20); do
    id=$(profile "$naive" last)
    [ -n "$id" ] && [ "$id" -gt "$2" ] && return 0
    sleep 2
  done
  return 1
}
# down: the VPN stopped, and a request of the emulator's comes from the runner's own address again
down() {
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null || fail "the quick toggle did not stop ($1)"
  for i in $(seq 10); do
    fetch "after-$1-$i-$RANDOM"
    [ -n "$from" ] && [ "$from" != "$naive_stage" ] && break
    sleep 3
  done
}
for i in $(seq 10); do
  fetch "before-naive-$i-$RANDOM"
  [ -n "$from" ] && [ "$from" != "$slip_stage" ] && break
  sleep 3
done
# roots VALUE: the app stopped, its trusted-roots setting written (configuration.db, a string) and the core's log
# begun anew: what the core says from here on is said under that setting
roots() {
  timeout 20 adb shell am force-stop "$pkg"
  timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('rootStore', 5, CAST('$1' AS BLOB));\"" ||
    fail "the root store setting not written (sqlite3 on the emulator)"
  timeout 20 adb shell "rm -f /data/data/$pkg/cache/neko.log"
}
# refused ID WHAT: the profile started, and a request that goes nowhere with Chromium's "cert authority invalid" in
# the core's log; then the VPN down
refused() {
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$1" > /dev/null ||
    fail "the quick toggle did not start (naive, $2)"
  local no=no
  for i in $(seq 10); do
    fetch "naive-refused-$i-$RANDOM"
    [ "$from" = "$naive_stage" ] && fail "naive, $2: the server's certificate was taken, the request came from $from"
    timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
    if [ -z "$from" ] && grep -q "cert authority invalid" "$out/neko-naive.log" 2> /dev/null; then no=yes; break; fi
    sleep 3
  done
  if [ "$no" != yes ]; then
    echo "--- what naive said"
    grep -a "naive" "$out/neko-naive.log" 2> /dev/null | tail -n 20 | cut -c1-400
    fail "naive, $2: no request lost to an unknown authority (the last from '${from:-nowhere}', nc said: $last)"
  fi
  echo "naive, $2: the request went nowhere, and the core's log says:"
  grep -m1 "cert authority invalid" "$out/neko-naive.log" | cut -c1-400
  down naive-refused
}
# The stage's root is on the phone as its user's. A profile that names no root has what the app's setting gives
# Chromium besides Chrome's list (libcore/naive_roots.go): nothing under Chrome's list, the phone's roots under the
# system's store, and those over HTTP/2 only: over QUIC Chromium wants a root of Chrome's list
roots chrome
imported "$(cat "$naive_links/h2.link")" 0 || fail "no naive profile from the link without a root"
bare=$id
echo "the naive profile without a root: $bare"
refused "$bare" "Chrome's list, no root in the profile"
roots system
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$bare" > /dev/null ||
  fail "the quick toggle did not start (naive, the system's store)"
for i in $(seq 20); do
  fetch "naive-system-$i-$RANDOM"
  [ "$from" = "$naive_stage" ] && [ "$carried" = yes ] && break
  sleep 3
done
if [ "$from" != "$naive_stage" ] || [ "$carried" != yes ]; then
  timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
  echo "--- what naive said"
  grep -a "naive" "$out/neko-naive.log" 2> /dev/null | tail -n 20 | cut -c1-400
  fail "naive under the system's store, the root installed on the phone: from '${from:-nowhere}', token $carried, want the stage $naive_stage (nc said: $last)"
fi
echo "naive under the system's store, HTTP/2: the runner's server saw the request from $from"
# under the system's store naive is held to no list: the phone's roots are in none
timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
grep -aq "is held to the" "$out/neko-naive.log" 2> /dev/null &&
  fail "naive under the system's store is held to a list by key pins"
down naive-system
# the same over QUIC: a root of the phone's is not one Chrome knows, and the request goes nowhere
roots system
imported "$(cat "$naive_links/quic.link")" "$bare" || fail "no naive profile from the QUIC link without a root"
bare_quic=$id
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$bare_quic" > /dev/null ||
  fail "the quick toggle did not start (naive over QUIC, the system's store)"
lost=0
for i in $(seq 6); do
  fetch "naive-system-quic-$i-$RANDOM"
  [ "$from" = "$naive_stage" ] &&
    fail "naive over QUIC took a root of the phone's (the system's store): the request came from $from"
  [ -z "$from" ] && lost=$((lost + 1))
  sleep 3
done
timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
[ "$lost" -gt 0 ] || fail "naive over QUIC under the system's store: no request went through the VPN at all"
# lost in the QUIC handshake, not on the way: Chromium ends a session whose root it does not know as a protocol
# error (ERR_QUIC_PROTOCOL_ERROR; the verifier's own code stays in the connection's details), on some platforms as
# a failed handshake. That alone would also be the word for a stand whose QUIC is broken: the same server over
# QUIC with the root in the profile, further down, is what tells the two apart. A port nobody answers would time
# out and say none of these
quic_said=$(grep -a "outbound/naive" "$out/neko-naive.log" 2> /dev/null |
  grep -aiE "quic protocol error|quic handshake failed|quic cert root not known|cert authority invalid" | head -1 | cut -c1-400)
if [ -z "$quic_said" ]; then
  echo "--- what naive said"
  grep -a "naive" "$out/neko-naive.log" 2> /dev/null | tail -n 20 | cut -c1-400
  fail "naive over QUIC under the system's store: $lost requests lost, but not in the QUIC handshake"
fi
echo "naive under the system's store, QUIC: $lost requests of 6 went nowhere, none through, and the core's log says:"
echo "$quic_said"
down naive-system-quic
# the switch (off by default): naive over QUIC takes the phone's roots as over HTTP/2. The same profile carries
timeout 20 adb shell am force-stop "$pkg"
timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('naiveQuicPhoneRoots', 1, x'01');\"" ||
  fail "the switch for naive over QUIC not written (sqlite3 on the emulator)"
timeout 20 adb shell "rm -f /data/data/$pkg/cache/neko.log"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$bare_quic" > /dev/null ||
  fail "the quick toggle did not start (naive over QUIC, the switch on)"
for i in $(seq 20); do
  fetch "naive-system-quic-on-$i-$RANDOM"
  [ "$from" = "$naive_stage" ] && [ "$carried" = yes ] && break
  sleep 3
done
if [ "$from" != "$naive_stage" ] || [ "$carried" != yes ]; then
  timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
  echo "--- what naive said"
  grep -a "naive" "$out/neko-naive.log" 2> /dev/null | tail -n 20 | cut -c1-400
  fail "naive over QUIC under the system's store with the switch on: from '${from:-nowhere}', token $carried, want the stage $naive_stage (nc said: $last)"
fi
echo "naive under the system's store, QUIC, the switch on: the runner's server saw the request from $from"
down naive-system-quic-on
# the switch lifts the question of the root and nothing else: a key pin that is not the server's still refuses
timeout 20 adb shell am force-stop "$pkg"
timeout 20 adb shell "rm -f /data/data/$pkg/cache/neko.log"
imported "$(cat "$naive_links/quic-badpin.link")" "$bare_quic" || fail "no naive profile from the QUIC link with another key's pin"
badpin=$id
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$badpin" > /dev/null ||
  fail "the quick toggle did not start (naive over QUIC, another key's pin)"
lost=0
for i in $(seq 6); do
  fetch "naive-quic-badpin-$i-$RANDOM"
  [ "$from" = "$naive_stage" ] &&
    fail "naive over QUIC with the switch on took a server whose key is not the pinned one: the request came from $from"
  [ -z "$from" ] && lost=$((lost + 1))
  sleep 3
done
timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
[ "$lost" -gt 0 ] || fail "naive over QUIC with another key's pin: no request went through the VPN at all"
echo "naive over QUIC, the switch on, another key's pin: $lost requests of 6 went nowhere, none through; naive said:"
grep -a "outbound/naive" "$out/neko-naive.log" 2> /dev/null | grep -aiE "pinned|quic protocol error|quic handshake failed" | head -1 | cut -c1-400
down naive-quic-badpin
timeout 20 adb shell am force-stop "$pkg"
timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('naiveQuicPhoneRoots', 1, x'00');\"" ||
  fail "the switch for naive over QUIC not written back"
# and back: the list again, the file of the phone's roots emptied
roots chrome
refused "$bare" "back to Chrome's list"
id=$badpin
# the same server with its root in the profile: Chromium of the APK's library carries, over HTTP/2 and over QUIC
for carriage in h2 quic; do
  imported "$(cat "$naive_links/$carriage-cert.link")" "$id" || fail "no naive profile from the $carriage link"
  echo "the naive profile with the root, $carriage: $id"
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
    fail "the quick toggle did not start (naive, $carriage)"
  for i in $(seq 20); do
    fetch "naive-$carriage-$i-$RANDOM"
    [ "$from" = "$naive_stage" ] && [ "$carried" = yes ] && break
    sleep 3
  done
  if [ "$from" != "$naive_stage" ] || [ "$carried" != yes ]; then
    timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
    echo "--- what naive said"
    grep -a "naive" "$out/neko-naive.log" 2> /dev/null | tail -n 20 | cut -c1-400
    fail "naive over $carriage with the profile's root: from '${from:-nowhere}', token $carried, want the stage $naive_stage (nc said: $last)"
  fi
  echo "naive over $carriage: the runner's server saw the request from $from"
  # Chromium's engine in the core: idle, under load, and what of it stays once the VPN is down
  memory "naive-$carriage"
  load down 25
  sleep 12
  memory "naive-$carriage-down-load"
  wait "${loads[@]}" 2> /dev/null
  load up 25
  sleep 15
  memory "naive-$carriage-up-load"
  wait "${loads[@]}" 2> /dev/null
  down "naive-$carriage"
  sleep 10
  memory "naive-$carriage-off" - go
done

echo "== naive against a public site: Chromium's list and the list of the setting, both"
# a site that is no naive server: its chain is to pass (a certificate of a public CA, the roots the phone gave left
# out), and the CONNECT to fail on something else than the certificate. Under a list the core holds naive to that
# list besides Chromium's own (the keys of its roots as key pins) and says so; a root of a public CA is in both.
# The site is Google's on purpose: Chromium ends its chain at an intermediate it has as a trust anchor (WE2), with
# no root in it, and the pins have to hold that intermediate's key (1.50.0 before its release refused it here)
imported "$(cat "$naive_links/public.link")" "$id" || fail "no naive profile from the link to a public site"
public=$id
for list in chrome mozilla; do
  roots "$list"
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$public" > /dev/null ||
    fail "the quick toggle did not start (naive, a public site, $list)"
  said=
  for i in $(seq 8); do
    fetch "naive-public-$list-$i-$RANDOM"
    timeout 30 adb pull "/data/data/$pkg/cache/neko.log" "$out/neko-naive.log" > /dev/null 2>&1
    said=$(grep -a "outbound/naive" "$out/neko-naive.log" 2> /dev/null | grep -aiE "fail|error|status" | head -1 | cut -c1-400)
    [ -n "$said" ] && break
    sleep 3
  done
  grep -q "cert authority invalid" "$out/neko-naive.log" 2> /dev/null &&
    fail "naive does not take a public site's certificate under the $list list: $said"
  grep -q "pinned key" "$out/neko-naive.log" 2> /dev/null &&
    fail "naive under the $list list: a public site's root is not among the list's keys: $said"
  held=$(grep -a "outbound/naive" "$out/neko-naive.log" 2> /dev/null | grep -aoE "held to the $list list besides Chromium's own \([0-9]+ keys" | head -1)
  [ -n "$held" ] || fail "naive under the $list list: the core does not say it holds the chain to the list (its key pins are not set)"
  if [ -n "$said" ]; then
    echo "naive against a public site, $list: $held; the certificate passed, and then: $said"
  else
    echo "::warning::naive against a public site, $list: $held; the core's log has no word of naive's connection (nc said: $last)"
  fi
  down "naive-public-$list"
done
roots chrome
id=$public

# the cores run in the service's process (UrlTest.doTest with the service): the window's row keeps what the dialog
# draws, the service's row takes the cores (docs/research/memory.md: in the window they left ~25 MB behind)
echo "== memory: a URL test of the group on the screen (a core for each profile in the service's process, five at once)"
timeout 60 adb shell am start -n "$pkg/$pkg.ui.MainActivity" > /dev/null 2>&1
sleep 5
# on the main screen (ui/home), its Connection tile opens the configs' sheet (ui/home/ConfigsSheet)
timeout 30 adb shell uiautomator dump /sdcard/ui.xml > /dev/null 2>&1
timeout 30 adb pull /sdcard/ui.xml "$out/ui.xml" > /dev/null 2>&1
xy=$(python3 -I "$here/e2e-memory.py" tap "$out/ui.xml" "Connection")
# shellcheck disable=SC2086 # x and y
[ -n "$xy" ] && timeout 20 adb shell input tap $xy && sleep 3
memory ui-before-test go
# a group's head has its URL test's button, named "Test the group NAME" to a screen reader: the first group's (the
# links' profiles, without a group)
if tap_on "Test the group *"; then
  sleep 45
  memory ui-after-test go
else
  echo "::warning::memory: no URL test started (no group's test button on the screen)"
fi
# the sheet closed
timeout 10 adb shell input keyevent KEYCODE_BACK
# Chromium's own complaint about a file without roots: the library says nothing of it on Android
if timeout 60 adb logcat -d 2> /dev/null | grep -q "No CA certificates were found"; then
  fail "Chromium complains of the empty file of roots (No CA certificates were found)"
fi

echo "== naive's ClientHello as this phone sends it, against the one captured from Chrome"
# a profile to a port of the runner's that reads the first TLS record and closes: what Chromium of the APK's library
# sends first, on Android. No capture is a failure (naive did not connect at all); a difference from Chrome's is a
# warning, as in raycontrol-interop: the captured Chrome and the library's Chromium are of different versions
rm -f "$out/naive-hello.hex"
python3 -I "$here/hello.py" capture "$runner:18447" "$out/naive-hello.hex" &
hello_pid=$!
imported "$(cat "$naive_links/hello.link")" "$id" || fail "no naive profile from the ClientHello link"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
  fail "the quick toggle did not start (naive, the ClientHello)"
for i in $(seq 10); do
  fetch "naive-hello-$i-$RANDOM"
  [ -s "$out/naive-hello.hex" ] && break
  sleep 3
done
# the capture ends once it has its record (or after its two minutes without a connection)
wait "$hello_pid" || true
[ -s "$out/naive-hello.hex" ] || fail "no ClientHello captured from naive on the emulator"
# two versions, which may differ: the Chromium the library in this APK was built from (the version string it carries)
# and the Chrome the reference was captured from (the core's chromehello/SOURCE, re-captured by hand from
# fingerprint.yml's artifact)
# the library carries more than one version-like string (an older Chromium's among them, 153.0.8010.0 in 158's):
# the build's own is the highest
lib_version=$(unzip -p "$apk" 'lib/x86_64/*.so' 2> /dev/null | grep -a -o -E '\b1[0-9]{2}\.0\.[0-9]{4}\.[0-9]+\b' |
  sort -u -V | tail -1)
echo "naive's library in this APK: Chromium ${lib_version:-(no version string found)}"
echo "the reference ClientHello: $(cat "$naive_links/chrome-hello.source" 2> /dev/null)"
python3 -I "$here/hello.py" compare "$naive_links/chrome-hello.hex" "$out/naive-hello.hex" ||
  echo "::warning::the ClientHello of naive on the emulator could not be compared with Chrome's"
down naive-hello

echo "== naive's QUIC first flight as this phone sends it, against Chrome's"
# a QUIC profile to a UDP port of the runner's that only listens: quicinitial takes the Initial packets until the
# ClientHello in them is whole and opens them (their keys come from the connection ID the client picks). The packets'
# shape and the ClientHello against Chrome's (.github/fingerprint, from fingerprint.yml); a difference is a warning,
# as for TCP. No capture is a warning too: naive over QUIC itself is checked above, this is the capture's
if [ -x "$naive_links/quicinitial" ] && [ -s "$naive_links/quic-hello.link" ]; then
  rm -f "$out/naive-quic-initial.hex"
  "$naive_links/quicinitial" capture "$runner:18448" "$out/naive-quic-initial.hex" &
  quic_pid=$!
  imported "$(cat "$naive_links/quic-hello.link")" "$id" || fail "no naive profile from the QUIC first flight link"
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$id" > /dev/null ||
    fail "the quick toggle did not start (naive, the QUIC first flight)"
  for i in $(seq 10); do
    fetch "naive-quic-hello-$i-$RANDOM"
    [ -s "$out/naive-quic-initial.hex" ] && break
    sleep 3
  done
  # the capture ends once the ClientHello is whole (or after its two minutes without a datagram)
  kill "$quic_pid" 2> /dev/null || true
  wait "$quic_pid" 2> /dev/null || true
  if [ -s "$out/naive-quic-initial.hex" ] &&
    "$naive_links/quicinitial" open "$out/naive-quic-initial.hex" "$out/naive-quic-hello.hex"; then
    if [ -s "$naive_links/chrome-quic-initial.hex" ]; then
      echo "Chrome's QUIC first flight: $(cat "$naive_links/chrome-quic-initial.source" 2> /dev/null)"
      "$naive_links/quicinitial" compare "$naive_links/chrome-quic-initial.hex" "$out/naive-quic-initial.hex" || true
      "$naive_links/quicinitial" open "$naive_links/chrome-quic-initial.hex" "$out/chrome-quic-hello.hex" > /dev/null &&
        python3 -I "$here/hello.py" compare "$out/chrome-quic-hello.hex" "$out/naive-quic-hello.hex" ||
        echo "::warning::the QUIC ClientHello of naive on the emulator could not be compared with Chrome's"
    else
      echo "no QUIC first flight of Chrome's in .github/fingerprint yet: nothing to compare with"
    fi
  else
    echo "::warning::no QUIC first flight captured from naive on the emulator, or it did not open"
  fi
  down naive-quic-hello
fi

echo "== an app the VPN leaves out, bound to tun0 (keqdroid's finding): refused"
# Per-app proxy, bypass mode: com.android.shell (uid 2000) left out of the VPN, root (the fetches) still in it. An app
# outside the VPN can still bind a socket of its own to tun0 by name (SO_BINDTODEVICE): the system lets it, the
# packets go into the tun, and the core finds no owner for them (uid -1). Through the node, the request reaches the
# runner from the node's address: the app learns it. A plain socket of uid 2000 goes around the VPN, from the
# runner's own. bindleak (ci.yml) is that app's socket. The app's rule (ConfigBuilder's outsideVpnGuard) refuses
# such a connection: a request that comes from the node's address fails the run.
leak=skipped
if [ -x "$naive_links/bindleak" ] && timeout 20 adb shell "command -v sqlite3" > /dev/null 2>&1; then
  timeout 30 adb push "$naive_links/bindleak" /data/local/tmp/bindleak > /dev/null &&
    timeout 10 adb shell chmod 755 /data/local/tmp/bindleak
  timeout 20 adb shell am force-stop "$pkg"
  timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('proxyApps', 1, X'01'), ('bypassMode', 1, X'01'), ('individual', 5, CAST('com.android.shell' AS BLOB));\"" ||
    echo "::warning::the per-app settings not written"
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$hy2" > /dev/null 2>&1
  for i in $(seq 10); do
    fetch "perapp-$i-$RANDOM"
    [ "$from" = "$node" ] && break
    sleep 3
  done
  echo "root, in the VPN: from ${from:-nowhere}"
  shell_fetch() {
    local tag="$2-$RANDOM" body
    body=$(timeout 40 adb shell "su 2000 /data/local/tmp/bindleak $1 $runner:$port /e2e?$tag" 2>&1 | tr -d '\r')
    sleep 1
    shell_from=$(grep -F "\"GET /e2e?$tag " "$weblog" | head -1 | cut -d' ' -f1)
    shell_said=$(head -c 200 <<< "$body")
  }
  if [ "$from" != "$node" ]; then
    # per-app proxy with the guard's rule: the apps the VPN takes must still go through it
    fail "per-app proxy (com.android.shell left out): root's request did not go through the VPN (from ${from:-nowhere})"
  else
    shell_fetch - shell-plain
    echo "uid 2000, a plain socket: from ${shell_from:-nowhere} (said: $shell_said)"
    plain_from=$shell_from
    shell_fetch tun0 shell-tun0
    echo "uid 2000, bound to tun0: from ${shell_from:-nowhere} (said: $shell_said)"
    if [ "$shell_from" = "$node" ]; then
      fail "an app the VPN leaves out reached the internet through the tunnel by binding to tun0: the node's address leaks to it"
    elif [ -n "$shell_from" ]; then
      leak="no (from $shell_from)"
    else
      # refused by the rule: the connection reset, or no answer
      leak="no (refused: $(head -1 <<< "$shell_said"))"
    fi
    [ "$plain_from" = "$node" ] && echo "::warning::uid 2000 went through the VPN with a plain socket: the per-app bypass did not take"
  fi
  timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null 2>&1
  timeout 20 adb shell am force-stop "$pkg"
  timeout 20 adb shell "sqlite3 /data/data/$pkg/databases/configuration.db \"INSERT OR REPLACE INTO KeyValuePair (key, valueType, value) VALUES ('proxyApps', 1, X'00');\"" ||
    echo "::warning::the per-app setting not taken back"
else
  echo "no bindleak or no sqlite3 on the emulator: skipped"
fi
echo "tun0 leak: $leak"
[ -n "${GITHUB_STEP_SUMMARY:-}" ] && echo "tun0 bound by an app outside the VPN: **$leak**" >> "$GITHUB_STEP_SUMMARY"

echo "== memory: the VPN through Hysteria2 again, the app off the screen"
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" --el profile "$hy2" > /dev/null 2>&1
for i in $(seq 10); do
  fetch "background-$i-$RANDOM"
  [ "$from" = "$node" ] && break
  sleep 3
done
memory foreground-vpn go go
# UI_HIDDEN for the app's process from the system (its onTrimMemory: ForceGc, the line in the log)
timeout 10 adb shell input keyevent KEYCODE_HOME
sleep 60
memory background-vpn log go
timeout 60 adb shell am start -n "$pkg/$pkg.QuickToggleShortcut" > /dev/null 2>&1

finish 0
