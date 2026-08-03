#!/usr/bin/env bash
set -Eeuo pipefail

host="${SHIP_PROOF_HOST:-root@128.140.3.159}"
known_hosts="${SHIP_PROOF_KNOWN_HOSTS:-/tmp/ship-proof-known_hosts}"
human=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts")
keydir=$(mktemp -d /tmp/ship-p6-keys.XXXXXX)
conf=/etc/ssh/sshd_config.d/90-ship-proof-p6.conf
gateway=/usr/local/libexec/ship-proof-p6-gateway
product_keys=/etc/ship/authorized_keys
setup_done=0

cleanup() {
  rc=$?
  trap - EXIT
  if [ "$setup_done" -eq 1 ]; then
    ssh "${human[@]}" "$host" "rm -f '$conf' '$gateway' '$product_keys' /root/.ssh/rc /root/ship-proof-p6-rc-ran; rmdir /etc/ship 2>/dev/null || true; sshd -t && systemctl reload ssh" >/dev/null 2>&1 || true
  fi
  rm -rf "$keydir"
  exit "$rc"
}
trap cleanup EXIT

ssh-keygen -q -t ed25519 -N '' -C ship-proof-p6-old -f "$keydir/old"
ssh-keygen -q -t ed25519 -N '' -C ship-proof-p6-new -f "$keydir/new"

ssh "${human[@]}" "$host" "test ! -e '$conf'; test ! -e '$gateway'; test ! -e /root/.ssh/rc; install -d -m 0700 /etc/ship; install -d -m 0755 /usr/local/libexec"
ssh "${human[@]}" "$host" "install -m 0700 /dev/stdin '$gateway'" <<'REMOTE'
#!/bin/sh
printf 'GATEWAY actor=c_ship_proof\n'
printf 'ORIGINAL_COMMAND=%s\n' "${SSH_ORIGINAL_COMMAND-}"
if [ -t 0 ]; then printf 'TTY_STDIN=yes\n'; else printf 'TTY_STDIN=no\n'; fi
if [ -t 1 ]; then printf 'TTY_STDOUT=yes\n'; else printf 'TTY_STDOUT=no\n'; fi
if [ -n "${SSH_AUTH_SOCK-}" ]; then printf 'AGENT_SOCKET=present\n'; else printf 'AGENT_SOCKET=absent\n'; fi
case "${SSH_ORIGINAL_COMMAND-}" in
  hold-forward) sleep 10 ;;
esac
REMOTE

old_pub=$(cat "$keydir/old.pub")
printf 'restrict,command="%s c_ship_proof" %s\n' "$gateway" "$old_pub" | ssh "${human[@]}" "$host" "install -m 0600 /dev/stdin '$product_keys'"
ssh "${human[@]}" "$host" "install -m 0644 /dev/stdin '$conf'; sshd -t; systemctl reload ssh" <<'REMOTE'
# Ship P6 proof: preserve ordinary keys and add one root-owned forced-command file.
AuthorizedKeysFile .ssh/authorized_keys .ssh/authorized_keys2 /etc/ship/authorized_keys
PermitRootLogin prohibit-password
REMOTE
setup_done=1

product_old=(-o BatchMode=yes -o IdentitiesOnly=yes -o IdentityFile="$keydir/old" -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts")
product_new=(-o BatchMode=yes -o IdentitiesOnly=yes -o IdentityFile="$keydir/new" -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$known_hosts")

printf '%s\n' '=== effective sshd boundary ==='
ssh "${human[@]}" "$host" "sshd -T | grep -E '^(permitrootlogin|authorizedkeysfile|disableforwarding|permittty|allowtcpforwarding|permitopen|x11forwarding) '; stat -c '%a %U:%G %n' /etc/ship '$product_keys' '$gateway'"

printf '%s\n' '=== ordinary human key remains break-glass ==='
test "$(ssh "${human[@]}" "$host" 'printf human-ok')" = human-ok
printf '%s\n' human-ok

printf '%s\n' '=== arbitrary command is data for the gateway, never executed ==='
arbitrary=$(ssh "${product_old[@]}" "$host" 'id; uname -a')
printf '%s\n' "$arbitrary"
grep -q '^GATEWAY actor=c_ship_proof$' <<<"$arbitrary"
grep -q '^ORIGINAL_COMMAND=id; uname -a$' <<<"$arbitrary"
! grep -q 'uid=0' <<<"$arbitrary"
grep -q '^AGENT_SOCKET=absent$' <<<"$arbitrary"

printf '%s\n' '=== PTY request is refused and gateway remains non-interactive ==='
pty=$(ssh -tt "${product_old[@]}" "$host" whoami 2>&1 || true)
printf '%s\n' "$pty"
grep -q 'PTY allocation request failed' <<<"$pty"
! grep -qx root <<<"$pty"

printf '%s\n' '=== subsystem request is forced through the same gateway ==='
subsystem=$(ssh -s "${product_old[@]}" "$host" sftp 2>&1 || true)
printf '%s\n' "$subsystem"
grep -q '^GATEWAY actor=c_ship_proof$' <<<"$subsystem"
grep -q '^ORIGINAL_COMMAND=.*sftp-server' <<<"$subsystem"

printf '%s\n' '=== user rc is disabled by restrict ==='
ssh "${human[@]}" "$host" "install -m 0700 /dev/stdin /root/.ssh/rc; rm -f /root/ship-proof-p6-rc-ran" <<'REMOTE'
#!/bin/sh
touch /root/ship-proof-p6-rc-ran
REMOTE
ssh "${product_old[@]}" "$host" rc-probe >/dev/null
ssh "${human[@]}" "$host" "test ! -e /root/ship-proof-p6-rc-ran; rm -f /root/.ssh/rc"
printf '%s\n' user-rc-refused

printf '%s\n' '=== local forwarding cannot open a server-side channel ==='
forward_out="$keydir/local-forward.out"
ssh -L 49333:127.0.0.1:22 -o ExitOnForwardFailure=yes "${product_old[@]}" "$host" hold-forward >"$forward_out" 2>&1 &
forward_pid=$!
sleep 2
set +e
banner=$(nc -w 2 127.0.0.1 49333 2>/dev/null)
nc_rc=$?
set -e
wait "$forward_pid" 2>/dev/null || true
cat "$forward_out"
printf 'local_forward_nc_rc=%s banner=%s\n' "$nc_rc" "$banner"
test -z "$banner"
grep -Eq 'administratively prohibited|port forwarding disabled' "$forward_out"

printf '%s\n' '=== remote forwarding request fails closed ==='
set +e
remote_forward=$(ssh -R 127.0.0.1:49334:127.0.0.1:22 -o ExitOnForwardFailure=yes "${product_old[@]}" "$host" hold-forward 2>&1)
remote_forward_rc=$?
set -e
printf 'remote_forward_rc=%s\n%s\n' "$remote_forward_rc" "$remote_forward"
test "$remote_forward_rc" -ne 0

printf '%s\n' '=== atomic credential rotation ==='
new_pub=$(cat "$keydir/new.pub")
printf 'restrict,command="%s c_ship_proof" %s\n' "$gateway" "$new_pub" | ssh "${human[@]}" "$host" "install -m 0600 /dev/stdin '$product_keys.next'; mv -f '$product_keys.next' '$product_keys'"
set +e
old_after=$(ssh "${product_old[@]}" "$host" after-rotation 2>&1)
old_after_rc=$?
set -e
printf 'old_key_after_rotation_rc=%s\n%s\n' "$old_after_rc" "$old_after"
test "$old_after_rc" -ne 0
new_after=$(ssh "${product_new[@]}" "$host" after-rotation)
printf '%s\n' "$new_after"
grep -q '^ORIGINAL_COMMAND=after-rotation$' <<<"$new_after"
test "$(ssh "${human[@]}" "$host" 'printf human-still-ok')" = human-still-ok
printf '%s\n' human-still-ok

printf '%s\n' 'P6 assertions passed'
