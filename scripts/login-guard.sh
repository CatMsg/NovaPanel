#!/bin/bash
set -Eeuo pipefail

JAIL_NAME="novapanel"
ROOT="${NOVAS_LOGIN_GUARD_ROOT:-}"
FILTER_DIR="${ROOT}/etc/fail2ban/filter.d"
JAIL_DIR="${ROOT}/etc/fail2ban/jail.d"
FILTER_FILE="${FILTER_DIR}/${JAIL_NAME}.conf"
JAIL_FILE="${JAIL_DIR}/${JAIL_NAME}.local"
FAIL2BAN_CLIENT="${NOVAS_FAIL2BAN_CLIENT:-fail2ban-client}"
SYSTEMCTL="${NOVAS_SYSTEMCTL:-systemctl}"

require_root() {
    if [[ -z "$ROOT" && ${EUID:-$(id -u)} -ne 0 ]]; then
        echo "login protection requires root" >&2
        exit 1
    fi
}

atomic_write() {
    local target="$1" content="$2" temporary
    mkdir -p "$(dirname "$target")" || return 1
    temporary=$(mktemp "$(dirname "$target")/.novapanel.XXXXXX") || return 1
    if ! printf '%s\n' "$content" > "$temporary" || ! chmod 0644 "$temporary" || ! mv -f "$temporary" "$target"; then
        rm -f "$temporary"
        return 1
    fi
}

restore_config_file() {
    local target="$1" snapshot="$2" existed="$3" restore_path
    if [[ "$existed" == true ]]; then
        restore_path=$(mktemp "$(dirname "$target")/.novapanel-restore.XXXXXX") || return 1
        rm -f "$restore_path" || return 1
        if ! cp -a "$snapshot" "$restore_path" || ! mv -f "$restore_path" "$target"; then
            rm -f "$restore_path"
            return 1
        fi
    else
        rm -f "$target" || return 1
    fi
}

rollback_config_files() {
    local backup_dir="$1" filter_existed="$2" jail_existed="$3" failed=0
    restore_config_file "$FILTER_FILE" "$backup_dir/filter" "$filter_existed" || failed=1
    restore_config_file "$JAIL_FILE" "$backup_dir/jail" "$jail_existed" || failed=1
    return "$failed"
}

fail_sync() {
    local message="$1" backup_dir="$2" filter_existed="$3" jail_existed="$4" reload_runtime="${5:-false}" rollback_ok=true runtime_ok=true
    if rollback_config_files "$backup_dir" "$filter_existed" "$jail_existed"; then
        echo "$message; previous NovaPanel configuration restored" >&2
        if [[ "$reload_runtime" == true ]] && ! "$FAIL2BAN_CLIENT" reload >/dev/null 2>&1; then
            if ! "$SYSTEMCTL" restart fail2ban >/dev/null 2>&1; then
                runtime_ok=false
                echo "WARNING: could not reload or restart Fail2ban with the restored configuration" >&2
            fi
        fi
    else
        rollback_ok=false
        echo "$message; WARNING: configuration rollback was incomplete" >&2
    fi
    if [[ "$rollback_ok" == true && "$runtime_ok" == true ]]; then
        if ! rm -rf "$backup_dir"; then
            echo "WARNING: could not remove rollback snapshot at $backup_dir" >&2
        fi
    else
        echo "WARNING: rollback snapshot retained at $backup_dir" >&2
    fi
    exit 1
}

select_banaction() {
    # Fail2ban's stock ufw action blocks the source from every destination
    # port. Multiport actions coexist with UFW while isolating the ban to the
    # NovaPanel TCP port, so an administrative SSH session cannot be blocked.
    if [[ -f "${ROOT}/etc/fail2ban/action.d/nftables-multiport.conf" ]] && command -v nft >/dev/null 2>&1; then
        printf '%s' 'nftables-multiport'
        return
    fi
    if [[ -f "${ROOT}/etc/fail2ban/action.d/iptables-multiport.conf" ]] && command -v iptables >/dev/null 2>&1; then
        printf '%s' 'iptables-multiport'
        return
    fi
    echo "no supported Fail2ban multiport action is available" >&2
    return 1
}

sync_guard() {
    local port="$1" ignore_list="${2:-}" action filter_config jail_config backup_dir filter_existed=false jail_existed=false
    [[ "$port" =~ ^[0-9]+$ ]] && ((port >= 1 && port <= 65535)) || {
        echo "invalid panel port: $port" >&2
        exit 1
    }
    command -v "$FAIL2BAN_CLIENT" >/dev/null 2>&1 || {
        echo "fail2ban-client is not installed" >&2
        exit 1
    }
    if [[ "$ignore_list" == *$'\n'* || "$ignore_list" == *$'\r'* || ! "$ignore_list" =~ ^[0-9A-Fa-f:./[:space:]]*$ ]]; then
        echo "invalid login protection allowlist" >&2
        exit 1
    fi
    action=$(select_banaction)
    filter_config='[Definition]
failregex = ^(?:WARNING - )?NOVAS_LOGIN_FAILED remote_ip=<HOST>$
ignoreregex =
journalmatch = _SYSTEMD_UNIT=novas.service'
    jail_config="[${JAIL_NAME}]
enabled = true
filter = ${JAIL_NAME}
backend = systemd
port = ${port}
protocol = tcp
maxretry = 3
findtime = 10m
bantime = 3600
usedns = no
ignoreip = 127.0.0.1/8 ::1${ignore_list:+ ${ignore_list}}
banaction = ${action}"

    backup_dir=$(mktemp -d "${TMPDIR:-/tmp}/novapanel-login-guard.XXXXXX") || {
        echo "cannot create login protection rollback snapshot" >&2
        exit 1
    }
    if [[ -e "$FILTER_FILE" || -L "$FILTER_FILE" ]]; then
        if ! cp -a "$FILTER_FILE" "$backup_dir/filter"; then
            rm -rf "$backup_dir"
            echo "cannot snapshot existing login protection filter" >&2
            exit 1
        fi
        filter_existed=true
    fi
    if [[ -e "$JAIL_FILE" || -L "$JAIL_FILE" ]]; then
        if ! cp -a "$JAIL_FILE" "$backup_dir/jail"; then
            rm -rf "$backup_dir"
            echo "cannot snapshot existing login protection jail" >&2
            exit 1
        fi
        jail_existed=true
    fi

    if ! atomic_write "$FILTER_FILE" "$filter_config"; then
        fail_sync "cannot write login protection filter" "$backup_dir" "$filter_existed" "$jail_existed"
    fi
    if ! atomic_write "$JAIL_FILE" "$jail_config"; then
        fail_sync "cannot write login protection jail" "$backup_dir" "$filter_existed" "$jail_existed"
    fi
    if ! "$FAIL2BAN_CLIENT" -t >/dev/null; then
        fail_sync "Fail2ban configuration validation failed" "$backup_dir" "$filter_existed" "$jail_existed"
    fi
    if ! "$SYSTEMCTL" enable --now fail2ban >/dev/null; then
        fail_sync "could not enable Fail2ban" "$backup_dir" "$filter_existed" "$jail_existed" true
    fi
    if ! "$FAIL2BAN_CLIENT" reload >/dev/null 2>&1; then
        if ! "$SYSTEMCTL" restart fail2ban; then
            fail_sync "could not reload or restart Fail2ban" "$backup_dir" "$filter_existed" "$jail_existed" true
        fi
    fi
    if ! "$FAIL2BAN_CLIENT" status "$JAIL_NAME" >/dev/null; then
        fail_sync "could not verify the Novapanel Fail2ban jail" "$backup_dir" "$filter_existed" "$jail_existed" true
    fi
    rm -rf "$backup_dir"
}

remove_guard() {
    if command -v "$FAIL2BAN_CLIENT" >/dev/null 2>&1; then
        "$FAIL2BAN_CLIENT" stop "$JAIL_NAME" >/dev/null 2>&1 || true
    fi
    rm -f "$FILTER_FILE" "$JAIL_FILE"
    if command -v "$FAIL2BAN_CLIENT" >/dev/null 2>&1; then
        "$FAIL2BAN_CLIENT" reload >/dev/null 2>&1 || true
    fi
}

require_root
case "${1:-}" in
sync)
    [[ $# -ge 2 && $# -le 3 ]] || { echo "usage: $0 sync PORT [IGNORE_LIST]" >&2; exit 2; }
    sync_guard "$2" "${3:-}"
    ;;
remove)
    [[ $# -eq 1 ]] || { echo "usage: $0 remove" >&2; exit 2; }
    remove_guard
    ;;
*)
    echo "usage: $0 {sync PORT [IGNORE_LIST]|remove}" >&2
    exit 2
    ;;
esac
