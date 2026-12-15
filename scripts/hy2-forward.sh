#!/usr/bin/env bash
set -euo pipefail

action="${1:-}"
tag="${2:-}"
listen_port="${3:-}"
ports_csv="${4:-}"
protocols_csv="${5:-tcp,udp}"
backend_override="${HY2_FORWARD_BACKEND:-auto}"
keep_file=""
expected_backend=""
ufw_blocks_changed=0

if [[ -z "${action}" ]]; then
  echo "usage: $0 <apply|remove|purge|prune|remove-chain> [tag_or_chain] [listen_port_or_family] [ports_csv] [protocols_csv]" >&2
  exit 1
fi

case "${action}" in
  apply|remove)
    if [[ -z "${tag}" ]]; then
      echo "usage: $0 <${action}> <tag> <listen_port> <ports_csv> [protocols_csv]" >&2
      exit 1
    fi
    ;;
  purge)
    ;;
  prune)
    expected_backend="${tag}"
    keep_file="${listen_port}"
    case "${expected_backend}" in
      ufw|iptables|nftables)
        ;;
      *)
        echo "invalid firewall backend for prune: ${expected_backend}" >&2
        exit 1
        ;;
    esac
    if [[ ! -f "${keep_file}" || ! -r "${keep_file}" ]]; then
      echo "managed-port keep list is missing or unreadable" >&2
      exit 1
    fi
    if ! awk 'length($0) != 18 || $0 !~ /^NPHY2_[a-f0-9]+$/ { exit 1 }' "${keep_file}"; then
      echo "managed-port keep list contains an invalid chain" >&2
      exit 1
    fi
    ;;
  remove-chain)
    if [[ ! "${tag}" =~ ^NPHY2_[a-f0-9]{12}$ ]]; then
      echo "invalid NovaPanel chain: ${tag}" >&2
      exit 1
    fi
    case "${listen_port}" in
      ipv4|ipv6|ip|ip6)
        ;;
      *)
        echo "invalid address family: ${listen_port}" >&2
        exit 1
        ;;
    esac
    ;;
  *)
    echo "invalid action: ${action}" >&2
    exit 1
    ;;
esac

if [[ "${action}" == "apply" ]]; then
  if [[ -z "${listen_port}" || ! "${listen_port}" =~ ^[0-9]+$ || "${listen_port}" -lt 1 || "${listen_port}" -gt 65535 ]]; then
    echo "invalid listen port: ${listen_port}" >&2
    exit 1
  fi
fi

normalize_protocols() {
  local raw="${1:-tcp,udp}"
  local part trimmed
  local seen="|"

  IFS=',' read -r -a parts <<< "${raw}"
  for part in "${parts[@]}"; do
    trimmed="$(printf '%s' "${part}" | tr -d '[:space:]' | tr '[:upper:]' '[:lower:]')"
    case "${trimmed}" in
      tcp|udp)
        if [[ "${seen}" != *"|${trimmed}|"* ]]; then
          seen="${seen}${trimmed}|"
          printf '%s\n' "${trimmed}"
        fi
        ;;
      "")
        ;;
      *)
        echo "invalid protocol token: ${trimmed}" >&2
        return 1
        ;;
    esac
  done
}

protocols=()
while IFS= read -r protocol; do
  if [[ -n "${protocol}" ]]; then
    protocols+=("${protocol}")
  fi
done < <(normalize_protocols "${protocols_csv}")
if [[ ${#protocols[@]} -eq 0 ]]; then
  protocols=(tcp udp)
fi

chain=""
begin_marker="# NOVAPANEL HY2 BEGIN"
end_marker="# NOVAPANEL HY2 END"
if [[ "${action}" == "remove-chain" ]]; then
  chain="${tag}"
elif [[ "${action}" != "purge" && "${action}" != "prune" ]]; then
  chain="NPHY2_$(printf '%s' "${tag}" | sha256sum | awk '{print substr($1, 1, 12)}')"
  begin_marker="# NOVAPANEL HY2 BEGIN ${chain}"
  end_marker="# NOVAPANEL HY2 END ${chain}"
fi

has_cmd() {
  command -v "$1" >/dev/null 2>&1
}

chain_is_kept() {
  local candidate="$1"
  grep -Fqx -- "${candidate}" "${keep_file}"
}

is_managed_chain() {
  [[ "$1" =~ ^NPHY2_[a-f0-9]{12}$ ]]
}

normalize_ports() {
  local raw="${1:-}"
  local part trimmed start end more
  local pairs=""

  while :; do
    if [[ "${raw}" == *,* ]]; then
      part="${raw%%,*}"
      raw="${raw#*,}"
      more=1
    else
      part="${raw}"
      more=0
    fi
    trimmed="$(printf '%s' "${part}" | tr -d '[:space:]')"
    if [[ -z "${trimmed}" ]]; then
      :
    elif [[ "${trimmed}" =~ ^([0-9]+)[-:]([0-9]+)$ ]]; then
      start="${BASH_REMATCH[1]}"
      end="${BASH_REMATCH[2]}"
      if [[ "${start}" -lt 1 || "${end}" -gt 65535 || "${start}" -gt "${end}" ]]; then
        echo "invalid server_ports range: ${trimmed}" >&2
        return 1
      fi
      pairs="${pairs}${start} ${end}"$'\n'
    elif [[ "${trimmed}" =~ ^[0-9]+$ ]]; then
      if [[ "${trimmed}" -lt 1 || "${trimmed}" -gt 65535 ]]; then
        echo "invalid server_ports token: ${trimmed}" >&2
        return 1
      fi
      pairs="${pairs}${trimmed} ${trimmed}"$'\n'
    else
      echo "invalid server_ports token: ${trimmed}" >&2
      return 1
    fi
    [[ "${more}" -eq 1 ]] || break
  done
  printf '%s' "${pairs}" | sort -n -k1,1 -k2,2 | awk '
    function emit() {
      if (start == end) print start
      else print start ":" end
    }
    NF == 2 && !active {
      start = $1
      end = $2
      active = 1
      next
    }
    NF == 2 && $1 <= end + 1 {
      if ($2 > end) end = $2
      next
    }
    NF == 2 {
      emit()
      start = $1
      end = $2
    }
    END {
      if (active) emit()
    }
  '
}

render_ufw_block() {
  local ports="${1:-}"
  local family_label="${2:-}"
  local output=""
  local port
  local protocol

  while IFS= read -r port; do
    if [[ -n "${port}" ]]; then
      for protocol in "${protocols[@]}"; do
        if [[ -n "${output}" ]]; then
          output="${output}"$'\n'
        fi
        output="${output}-A PREROUTING -p ${protocol} --dport ${port} -j REDIRECT --to-ports ${listen_port}"
      done
    fi
  done <<< "${ports}"

  if [[ -z "${output}" ]]; then
    printf ''
    return 0
  fi

  printf '%s\n' "${begin_marker} ${family_label}"
  printf '%s\n' "${output}"
  printf '%s\n' "${end_marker} ${family_label}"
}

strip_ufw_blocks() {
  local file="$1"
  local tmp

  [[ -f "${file}" ]] || return 0

  tmp="$(mktemp)"
  awk -v begin="${begin_marker}" -v end="${end_marker}" '
    BEGIN { skipping = 0 }
    index($0, begin " ") == 1 || $0 == begin {
      skipping = 1
      next
    }
    index($0, end " ") == 1 || $0 == end {
      skipping = 0
      next
    }
    !skipping { print }
  ' "${file}" > "${tmp}"

  if ! cmp -s "${file}" "${tmp}"; then
    mv "${tmp}" "${file}"
  else
    rm -f "${tmp}"
  fi
}

delete_direct_redirects() {
  local bin="$1"
  local redirects="${2:-}"
  local protocol port target_port

  if ! has_cmd "${bin}"; then
    return 0
  fi

  while read -r protocol port target_port; do
    if [[ -n "${protocol}" && -n "${port}" && -n "${target_port}" ]]; then
      delete_iptables_matches "${bin}" PREROUTING -p "${protocol}" --dport "${port}" -j REDIRECT --to-ports "${target_port}"
    fi
  done <<< "${redirects}"
}

delete_iptables_matches() {
  local bin="$1"
  shift
  local attempts=0
  local status output list_output

  if ! has_cmd "${bin}"; then
    return 0
  fi

  while :; do
    if output="$(LC_ALL=C "${bin}" -t nat -C "$@" 2>&1)"; then
      attempts=$((attempts + 1))
      if [[ "${attempts}" -gt 256 ]]; then
        echo "too many matching firewall rules while removing: ${bin} $*" >&2
        return 1
      fi
      if output="$("${bin}" -t nat -D "$@" 2>&1)"; then
        continue
      else
        status=$?
        echo "failed to remove firewall rule (exit ${status}): ${bin} $* ${output}" >&2
        return 1
      fi
    else
      status=$?
      if [[ "${status}" -eq 1 ]]; then
        return 0
      fi
      # iptables-nft returns 2 when a jump's target chain is already absent.
      # Only treat this as a no-op after a successful, complete NAT table read.
      if [[ "${status}" -eq 2 && "$#" -eq 5 && "${1}" == PREROUTING && "${2}" == -p && \
            ( "${3}" == tcp || "${3}" == udp ) && "${4}" == -j ]] && \
         is_managed_chain "${5}" && [[ "${output}" == *"Chain '${5}' does not exist"* ]]; then
        if ! list_output="$(LC_ALL=C "${bin}" -t nat -S 2>&1)"; then
          echo "failed to inspect firewall table while checking absent chain: ${bin} ${list_output}" >&2
          return 1
        fi
        if ! printf '%s\n' "${list_output}" | awk -v chain="${5}" '
          ($1 == "-N" && $2 == chain) || $1 == ":" chain { found = 1 }
          $1 == "-A" { for (i = 3; i < NF; i++) if ($i == "-j" && $(i+1) == chain) found = 1 }
          END { exit !found }
        '; then
          return 0
        fi
      fi
      echo "failed to inspect firewall rule (exit ${status}): ${bin} $* ${output}" >&2
      return 1
    fi
  done
}

clear_iptables_chain() {
  local bin="$1"
  local chain_name="$2"
  local status output

  if ! has_cmd "${bin}"; then
    return 0
  fi

  if output="$("${bin}" -t nat -S "${chain_name}" 2>&1)"; then
    :
  else
    status=$?
    if [[ "${status}" -eq 1 ]]; then
      return 0
    fi
    echo "failed to inspect firewall chain (exit ${status}): ${bin} ${chain_name} ${output}" >&2
    return 1
  fi
  if output="$("${bin}" -t nat -F "${chain_name}" 2>&1)"; then
    :
  else
    status=$?
    echo "failed to flush firewall chain (exit ${status}): ${bin} ${chain_name} ${output}" >&2
    return 1
  fi
  if output="$("${bin}" -t nat -X "${chain_name}" 2>&1)"; then
    :
  else
    status=$?
    echo "failed to delete firewall chain (exit ${status}): ${bin} ${chain_name} ${output}" >&2
    return 1
  fi
}

collect_ufw_block_redirects() {
  local file="$1"

  [[ -f "${file}" ]] || return 0

  awk '
    /^# NOVAPANEL HY2 BEGIN/ {
      in_block = 1
      next
    }
    /^# NOVAPANEL HY2 END/ {
      in_block = 0
      next
    }
    in_block && $1 == "-A" && $2 == "PREROUTING" {
      proto = ""
      dport = ""
      target = ""
      for (i = 1; i <= NF; i++) {
        if ($i == "-p" && i + 1 <= NF) proto = $(i + 1)
        if ($i == "--dport" && i + 1 <= NF) dport = $(i + 1)
        if ($i == "--to-ports" && i + 1 <= NF) target = $(i + 1)
      }
      if (proto != "" && dport != "" && target != "") {
        print proto, dport, target
      }
    }
  ' "${file}"
}

remove_ufw_live_redirects() {
  local file="$1"
  local bin="$2"
  local redirects

  redirects="$(collect_ufw_block_redirects "${file}")"
  if [[ -n "${redirects}" ]]; then
    delete_direct_redirects "${bin}" "${redirects}"
  fi
}

remove_port_live_redirects() {
  local bin="$1"
  local normalized_ports="${2:-}"
  local port
  local protocol

  if ! has_cmd "${bin}"; then
    return 0
  fi

  while IFS= read -r port; do
    if [[ -n "${port}" && -n "${listen_port}" && "${listen_port}" =~ ^[0-9]+$ ]]; then
      for protocol in "${protocols[@]}"; do
        delete_iptables_matches "${bin}" PREROUTING -p "${protocol}" --dport "${port}" -j REDIRECT --to-ports "${listen_port}"
      done
    fi
  done <<< "${normalized_ports}"
}

rewrite_ufw_file() {
  local file="$1"
  local block="$2"
  local tmp
  local has_nat=0

  if [[ ! -f "${file}" && -z "${block}" ]]; then
    return 0
  fi

  tmp="$(mktemp)"
  if [[ -f "${file}" ]]; then
    NOVAPANEL_UFW_BLOCK="${block}" awk -v begin="${begin_marker}" -v end="${end_marker}" '
      BEGIN {
        block = ENVIRON["NOVAPANEL_UFW_BLOCK"]
        in_nat = 0
        skip = 0
        inserted = 0
        saw_nat = 0
      }
      $0 == begin || $0 == end || index($0, begin " ") == 1 || index($0, end " ") == 1 {
        if ($0 == begin || index($0, begin " ") == 1) {
          skip = 1
        } else if ($0 == end || index($0, end " ") == 1) {
          skip = 0
        }
        next
      }
      skip {
        next
      }
      $0 == "*nat" {
        saw_nat = 1
        in_nat = 1
        print
        next
      }
      in_nat && $0 == "COMMIT" {
        if (block != "") {
          print block
          inserted = 1
        }
        print
        in_nat = 0
        next
      }
      {
        print
      }
      END {
        if (!saw_nat && block != "") {
          print "*nat"
          print ":PREROUTING ACCEPT [0:0]"
          print ":INPUT ACCEPT [0:0]"
          print ":OUTPUT ACCEPT [0:0]"
          print ":POSTROUTING ACCEPT [0:0]"
          print block
          print "COMMIT"
        } else if (saw_nat && block != "" && inserted == 0) {
          print block
        }
      }
    ' "${file}" > "${tmp}"
  else
    if [[ -z "${block}" ]]; then
      rm -f "${tmp}"
      return 0
    fi
    {
      printf '%s\n' '*nat'
      printf '%s\n' ':PREROUTING ACCEPT [0:0]'
      printf '%s\n' ':INPUT ACCEPT [0:0]'
      printf '%s\n' ':OUTPUT ACCEPT [0:0]'
      printf '%s\n' ':POSTROUTING ACCEPT [0:0]'
      printf '%s\n' "${block}"
      printf '%s\n' 'COMMIT'
    } > "${tmp}"
  fi

  if [[ ! -f "${file}" ]] || ! cmp -s "${file}" "${tmp}"; then
    mv "${tmp}" "${file}"
  else
    rm -f "${tmp}"
  fi
}

read_ufw_state() {
  local output
  local state
  local status

  if output="$(ufw status 2>&1)"; then
    state="$(printf '%s\n' "${output}" | awk '
      {
        line = tolower($0)
        sub(/^[[:space:]]+/, "", line)
        sub(/[[:space:]]+$/, "", line)
        if (line == "status: active") { print "active"; exit }
        if (line == "status: inactive") { print "inactive"; exit }
      }
    ')"
    case "${state}" in
      active|inactive)
        printf '%s' "${state}"
        return 0
        ;;
      *)
        echo "failed to determine UFW status: ${output}" >&2
        return 1
        ;;
    esac
  else
    status=$?
    echo "failed to inspect UFW status (exit ${status}): ${output}" >&2
    return 1
  fi
}

reload_ufw() {
  local state
  local status
  local output

  if ! has_cmd ufw; then
    return 0
  fi
  if ! state="$(read_ufw_state)"; then
    return 1
  fi
  if [[ "${state}" != "active" ]]; then
    return 0
  fi
  if output="$(ufw reload 2>&1)"; then
    :
  else
    status=$?
    echo "failed to reload active UFW (exit ${status}): ${output}" >&2
    return 1
  fi
  if has_cmd fail2ban-client && fail2ban-client status novapanel >/dev/null 2>&1; then
    fail2ban-client reload --restart --if-exists novapanel >/dev/null 2>&1 || \
      fail2ban-client reload novapanel >/dev/null 2>&1 || true
  fi
}

apply_ufw_allow_rules() {
  local normalized_ports="${1:-}"
  local port_spec
  local protocol

  if ! has_cmd ufw; then
    return 0
  fi

  remove_ufw_allow_rules
  while IFS= read -r port_spec; do
    if [[ -n "${port_spec}" ]]; then
      for protocol in "${protocols[@]}"; do
        ufw allow "${port_spec}/${protocol}" comment "NovaPanel ${chain}" >/dev/null
      done
    fi
  done <<< "${normalized_ports}"
}

remove_ufw_allow_rules() {
  local marker="NovaPanel ${chain}"
  local marker_hex
  local file
  local tmp
  local removed_from_files=0
  local rule_number
  local status
  local status_code

  if ! has_cmd ufw; then
    return 0
  fi

  marker_hex="$(printf '%s' "${marker}" | od -An -tx1 | tr -d '[:space:]')"
  for file in /etc/ufw/user.rules /etc/ufw/user6.rules; do
    [[ -f "${file}" ]] || continue
    if ! grep -q "comment=${marker_hex}" "${file}"; then
      continue
    fi
    tmp="$(mktemp)"
    awk -v marker="comment=${marker_hex}" '
      BEGIN { remove_next = 0 }
      remove_next && $0 == "" { next }
      remove_next && $0 ~ /^-A / {
        remove_next = 0
        next
      }
      remove_next { remove_next = 0 }
      index($0, "### tuple ###") == 1 && index($0, marker) > 0 {
        remove_next = 1
        next
      }
      { print }
    ' "${file}" > "${tmp}"
    chmod --reference="${file}" "${tmp}"
    chown --reference="${file}" "${tmp}"
    mv "${tmp}" "${file}"
    removed_from_files=1
  done
  if [[ "${removed_from_files}" -eq 1 ]]; then
    return 0
  fi

  while :; do
    if status="$(ufw status numbered 2>&1)"; then
      :
    else
      status_code=$?
      echo "failed to inspect UFW rules (exit ${status_code}): ${status}" >&2
      return 1
    fi
    rule_number="$(
      printf '%s\n' "${status}" | awk -v marker="${marker}" '
        index($0, marker) {
          line = $0
          sub(/^[^[]*\[/, "", line)
          sub(/\].*$/, "", line)
          gsub(/[[:space:]]/, "", line)
          if (line ~ /^[0-9]+$/) {
            found = line
          }
        }
        END { print found }
      '
    )"
    [[ -n "${rule_number}" ]] || break
    if ! ufw --force delete "${rule_number}" >/dev/null 2>&1; then
      echo "failed to delete managed UFW rule ${rule_number} (${marker})" >&2
      return 1
    fi
  done
}

purge_ufw_allow_rules() {
  local marker_prefix
  local marker_hex_prefix
  local file
  local tmp
  local removed_from_files=0
  local rule_number
  local status
  local status_code

  if ! has_cmd ufw; then
    return 0
  fi

  marker_prefix="NovaPanel NPHY2_"
  marker_hex_prefix="$(printf '%s' "${marker_prefix}" | od -An -tx1 | tr -d '[:space:]')"
  for file in /etc/ufw/user.rules /etc/ufw/user6.rules; do
    [[ -f "${file}" ]] || continue
    if ! grep -q "comment=${marker_hex_prefix}" "${file}"; then
      continue
    fi
    tmp="$(mktemp)"
    awk -v marker="comment=${marker_hex_prefix}" '
      BEGIN { remove_next = 0 }
      remove_next && $0 == "" { next }
      remove_next && $0 ~ /^-A / {
        remove_next = 0
        next
      }
      remove_next { remove_next = 0 }
      index($0, "### tuple ###") == 1 && index($0, marker) > 0 {
        remove_next = 1
        next
      }
      { print }
    ' "${file}" > "${tmp}"
    chmod --reference="${file}" "${tmp}"
    chown --reference="${file}" "${tmp}"
    mv "${tmp}" "${file}"
    removed_from_files=1
  done
  if [[ "${removed_from_files}" -eq 1 ]]; then
    return 0
  fi

  while :; do
    if status="$(ufw status numbered 2>&1)"; then
      :
    else
      status_code=$?
      echo "failed to inspect UFW rules (exit ${status_code}): ${status}" >&2
      return 1
    fi
    rule_number="$(
      printf '%s\n' "${status}" | awk -v marker="${marker_prefix}" '
        index($0, marker) {
          line = $0
          sub(/^[^[]*\[/, "", line)
          sub(/\].*$/, "", line)
          gsub(/[[:space:]]/, "", line)
          if (line ~ /^[0-9]+$/) found = line
        }
        END { print found }
      '
    )"
    [[ -n "${rule_number}" ]] || break
    if ! ufw --force delete "${rule_number}" >/dev/null 2>&1; then
      echo "failed to delete managed UFW rule ${rule_number} (${marker_prefix}...)" >&2
      return 1
    fi
  done
}

remove_iptables() {
  local bin="$1"
  local normalized_ports="${2:-}"
  local protocol
  if ! has_cmd "${bin}"; then
    return 0
  fi

  remove_port_live_redirects "${bin}" "${normalized_ports}"

  for protocol in "${protocols[@]}"; do
    delete_iptables_matches "${bin}" PREROUTING -p "${protocol}" -j "${chain}"
  done

  clear_iptables_chain "${bin}" "${chain}"
}

purge_iptables_bin() {
  local bin="$1"
  local chain_name
  local list_output
  local status
  local all_protocols=(tcp udp)

  if ! has_cmd "${bin}"; then
    return 0
  fi

  if list_output="$("${bin}" -t nat -S 2>&1)"; then
    :
  else
    status=$?
    local list_output_lower
    list_output_lower="$(printf '%s' "${list_output}" | tr '[:upper:]' '[:lower:]')"
    if [[ "${list_output_lower}" == *"table 'nat' does not exist"* || \
          "${list_output_lower}" == *"table \`nat' does not exist"* || \
          "${list_output_lower}" == *"table does not exist"* ]]; then
      return 0
    fi
    echo "failed to inspect managed ${bin} chains before purge (exit ${status}): ${list_output}" >&2
    return 1
  fi

  while IFS= read -r chain_name; do
    [[ "${chain_name}" == NPHY2_* ]] || continue
    for protocol in "${all_protocols[@]}"; do
      delete_iptables_matches "${bin}" PREROUTING -p "${protocol}" -j "${chain_name}"
    done
    clear_iptables_chain "${bin}" "${chain_name}"
  done < <(printf '%s\n' "${list_output}" | awk '/^:NPHY2_/ {sub(/^:/, "", $1); print $1} /^-A PREROUTING .* -j NPHY2_/ {print $NF}' | sort -u)
}

prune_iptables_bin() {
  local bin="$1"
  local chain_name
  local list_output
  local status
  local list_output_lower

  if ! has_cmd "${bin}"; then
    return 0
  fi
  if list_output="$(${bin} -t nat -S 2>&1)"; then
    :
  else
    status=$?
    list_output_lower="$(printf '%s' "${list_output}" | tr '[:upper:]' '[:lower:]')"
    if [[ "${list_output_lower}" == *"table 'nat' does not exist"* || \
          "${list_output_lower}" == *"table \`nat' does not exist"* || \
          "${list_output_lower}" == *"table does not exist"* ]]; then
      return 0
    fi
    echo "failed to inspect managed ${bin} chains before prune (exit ${status}): ${list_output}" >&2
    return 1
  fi

  while IFS= read -r chain_name; do
    is_managed_chain "${chain_name}" || continue
    if chain_is_kept "${chain_name}"; then
      continue
    fi
    delete_iptables_matches "${bin}" PREROUTING -p tcp -j "${chain_name}"
    delete_iptables_matches "${bin}" PREROUTING -p udp -j "${chain_name}"
    clear_iptables_chain "${bin}" "${chain_name}"
  done < <(printf '%s\n' "${list_output}" | awk '/^:NPHY2_/ {sub(/^:/, "", $1); print $1} /^-A PREROUTING .* -j NPHY2_/ {print $NF}' | sort -u)
}

remove_iptables_chain() {
  local bin="$1"
  local protocol

  if ! has_cmd "${bin}"; then
    return 0
  fi
  for protocol in tcp udp; do
    delete_iptables_matches "${bin}" PREROUTING -p "${protocol}" -j "${chain}"
  done
  clear_iptables_chain "${bin}" "${chain}"
}

apply_iptables() {
  local bin="$1"
  local normalized_ports="${2:-}"
  local port
  local protocol
  local cleanup_protocols=(tcp udp)
  local status
  local output

  if ! has_cmd "${bin}"; then
    return 0
  fi

  if [[ -z "${normalized_ports}" ]]; then
    remove_iptables "${bin}"
    return 0
  fi

  if output="$("${bin}" -t nat -N "${chain}" 2>&1)"; then
    :
  else
    status=$?
    # -N returns an error when the owned chain already exists; distinguish
    # that expected case from permission, table, and backend failures.
    if ! "${bin}" -t nat -S "${chain}" >/dev/null 2>&1; then
      echo "failed to create managed firewall chain (exit ${status}): ${bin} ${chain} ${output}" >&2
      return 1
    fi
  fi

  if output="$("${bin}" -t nat -F "${chain}" 2>&1)"; then
    :
  else
    status=$?
    echo "failed to flush managed firewall chain (exit ${status}): ${bin} ${chain} ${output}" >&2
    return 1
  fi

  for protocol in "${cleanup_protocols[@]}"; do
    delete_iptables_matches "${bin}" PREROUTING -p "${protocol}" -j "${chain}"
  done

  for protocol in "${protocols[@]}"; do
    if ! "${bin}" -t nat -C PREROUTING -p "${protocol}" -j "${chain}" >/dev/null 2>&1; then
      "${bin}" -t nat -A PREROUTING -p "${protocol}" -j "${chain}"
    fi
  done

  while IFS= read -r port; do
    if [[ -n "${port}" ]]; then
      for protocol in "${protocols[@]}"; do
        "${bin}" -t nat -A "${chain}" -p "${protocol}" --dport "${port}" -j REDIRECT --to-ports "${listen_port}"
      done
    fi
  done <<< "${normalized_ports}"
}

remove_nftables_family() {
  local family="$1"
  local status
  local list_output
  local output

  if ! has_cmd nft; then
    return 0
  fi

  if list_output="$(LC_ALL=C nft -a list table "${family}" nat 2>&1)"; then
    :
  else
    status=$?
    if [[ "${status}" -eq 1 && "${list_output}" == *"No such file or directory"* ]]; then
      return 0
    fi
    echo "failed to inspect nftables ${family} nat table (exit ${status}): ${list_output}" >&2
    return 1
  fi

  if ! printf '%s\n' "${list_output}" | awk -v chain="${chain}" '$1 == "chain" && $2 == chain { found = 1 } END { exit !found }'; then
    return 0
  fi
  if output="$(nft delete chain "${family}" nat "${chain}" 2>&1)"; then
    return 0
  else
    status=$?
  fi
  echo "failed to delete nftables ${family} nat chain ${chain} (exit ${status}): ${output}" >&2
  return 1
}

purge_nftables_family() {
  local family="$1"
  local chain_name
  local status list_output

  if ! has_cmd nft; then
    return 0
  fi

  if list_output="$(LC_ALL=C nft -a list table "${family}" nat 2>&1)"; then
    :
  else
    status=$?
    if [[ "${status}" -eq 1 && "${list_output}" == *"No such file or directory"* ]]; then
      return 0
    fi
    echo "failed to inspect nftables ${family} nat table (exit ${status}): ${list_output}" >&2
    return 1
  fi

  while IFS= read -r chain_name; do
    [[ -n "${chain_name}" ]] || continue
    if ! nft delete chain "${family}" nat "${chain_name}"; then
      echo "failed to delete NovaPanel nftables chain ${family} nat ${chain_name}" >&2
      return 1
    fi
  done < <(printf '%s\n' "${list_output}" | awk '/^chain NPHY2_/ {print $2}')
}

prune_nftables_family() {
  local family="$1"
  local chain_name
  local status list_output

  if ! has_cmd nft; then
    return 0
  fi
  if list_output="$(LC_ALL=C nft -a list table "${family}" nat 2>&1)"; then
    :
  else
    status=$?
    if [[ "${status}" -eq 1 && "${list_output}" == *"No such file or directory"* ]]; then
      return 0
    fi
    echo "failed to inspect nftables ${family} nat table before prune (exit ${status}): ${list_output}" >&2
    return 1
  fi

  while IFS= read -r chain_name; do
    is_managed_chain "${chain_name}" || continue
    if chain_is_kept "${chain_name}"; then
      continue
    fi
    if ! nft delete chain "${family}" nat "${chain_name}"; then
      echo "failed to delete stale NovaPanel nftables chain ${family} nat ${chain_name}" >&2
      return 1
    fi
  done < <(printf '%s\n' "${list_output}" | awk '$1 == "chain" && $2 ~ /^NPHY2_[a-f0-9]+$/ && length($2) == 18 {print $2}')
}

apply_nftables_family() {
  local family="$1"
  local normalized_ports="${2:-}"
  local port
  local nft_port
  local protocol
  local status
  local list_output
  local output

  if ! has_cmd nft; then
    return 0
  fi

  if [[ -z "${normalized_ports}" ]]; then
    remove_nftables_family "${family}"
    return 0
  fi

  if list_output="$(LC_ALL=C nft -a list table "${family}" nat 2>&1)"; then
    :
  else
    status=$?
    if [[ "${status}" -ne 1 || "${list_output}" != *"No such file or directory"* ]]; then
      echo "failed to inspect nftables ${family} nat table (exit ${status}): ${list_output}" >&2
      return 1
    fi
    if output="$(nft add table "${family}" nat 2>&1)"; then
      list_output="table ${family} nat {\n}"
    else
      status=$?
      echo "failed to create nftables ${family} nat table (exit ${status}): ${output}" >&2
      return 1
    fi
  fi

  if printf '%s\n' "${list_output}" | awk -v chain="${chain}" '$1 == "chain" && $2 == chain { found = 1 } END { exit !found }'; then
    if output="$(nft delete chain "${family}" nat "${chain}" 2>&1)"; then
      :
    else
      status=$?
      echo "failed to replace nftables ${family} nat chain ${chain} (exit ${status}): ${output}" >&2
      return 1
    fi
  fi

  nft add chain "${family}" nat "${chain}" '{ type nat hook prerouting priority -100; policy accept; }'

  while IFS= read -r port; do
    if [[ -n "${port}" ]]; then
      nft_port="${port/:/-}"
      for protocol in "${protocols[@]}"; do
        nft add rule "${family}" nat "${chain}" "${protocol}" dport "${nft_port}" redirect to :"${listen_port}"
      done
    fi
  done <<< "${normalized_ports}"
}

apply_ufw_file() {
  local file="$1"
  local family_label="$2"
  local normalized_ports="${3:-}"
  local block

  block="$(render_ufw_block "${normalized_ports}" "${family_label}")"
  rewrite_ufw_file "${file}" "${block}"
}

remove_ufw_file() {
  local file="$1"
  rewrite_ufw_file "${file}" ""
}

apply_ufw() {
  local normalized_ports="${1:-}"

  remove_ufw_live_redirects "/etc/ufw/before.rules" iptables
  remove_ufw_live_redirects "/etc/ufw/before6.rules" ip6tables
  remove_port_live_redirects iptables "${normalized_ports}"
  remove_port_live_redirects ip6tables "${normalized_ports}"
  apply_ufw_allow_rules "${normalized_ports}"
  apply_ufw_file "/etc/ufw/before.rules" "ip" "${normalized_ports}"
  apply_ufw_file "/etc/ufw/before6.rules" "ip6" "${normalized_ports}"
  reload_ufw
}

remove_ufw() {
  local normalized_ports="${1:-}"

  remove_ufw_live_redirects "/etc/ufw/before.rules" iptables
  remove_ufw_live_redirects "/etc/ufw/before6.rules" ip6tables
  remove_port_live_redirects iptables "${normalized_ports}"
  remove_port_live_redirects ip6tables "${normalized_ports}"
  remove_ufw_allow_rules "${normalized_ports}"
  remove_ufw_file "/etc/ufw/before.rules"
  remove_ufw_file "/etc/ufw/before6.rules"
  reload_ufw
}

purge_ufw() {
  remove_ufw_live_redirects "/etc/ufw/before.rules" iptables
  remove_ufw_live_redirects "/etc/ufw/before6.rules" ip6tables
  purge_ufw_allow_rules
  strip_ufw_blocks "/etc/ufw/before.rules"
  strip_ufw_blocks "/etc/ufw/before6.rules"
  reload_ufw
}

prune_ufw_allow_rules() {
  local rule_number
  local status
  local status_code
  local marker="NovaPanel NPHY2_"

  if ! has_cmd ufw; then
    return 0
  fi
  while :; do
    if status="$(ufw status numbered 2>&1)"; then
      :
    else
      status_code=$?
      echo "failed to inspect UFW rules before prune (exit ${status_code}): ${status}" >&2
      return 1
    fi
    rule_number="$(printf '%s\n' "${status}" | awk -v keep_file="${keep_file}" -v marker="${marker}" '
      BEGIN {
        while ((getline chain < keep_file) > 0) keep[chain] = 1
        close(keep_file)
      }
      index($0, marker) {
        marker_at = index($0, marker)
        chain = substr($0, marker_at + length("NovaPanel "))
        sub(/[^A-Za-z0-9_].*$/, "", chain)
        if (chain !~ /^NPHY2_[a-f0-9]+$/ || length(chain) != 18 || keep[chain]) next
        line = $0
        sub(/^[^[]*\[/, "", line)
        sub(/\].*$/, "", line)
        gsub(/[[:space:]]/, "", line)
        if (line ~ /^[0-9]+$/) found = line
      }
      END { print found }
    ')"
    [[ -n "${rule_number}" ]] || break
    if ! ufw --force delete "${rule_number}" >/dev/null 2>&1; then
      echo "failed to delete stale NovaPanel UFW rule ${rule_number}" >&2
      return 1
    fi
  done
}

prune_ufw_blocks_file() {
  local file="$1"
  local tmp

  [[ -f "${file}" ]] || return 0
  tmp="$(mktemp)"
  awk -v keep_file="${keep_file}" '
    BEGIN {
      while ((getline chain < keep_file) > 0) keep[chain] = 1
      close(keep_file)
      skipping = 0
    }
    /^# NOVAPANEL HY2 BEGIN / {
      chain = $5
      skipping = (chain ~ /^NPHY2_[a-f0-9]+$/ && length(chain) == 18 && !keep[chain])
      if (!skipping) print
      next
    }
    /^# NOVAPANEL HY2 END / {
      if (!skipping) print
      skipping = 0
      next
    }
    !skipping { print }
  ' "${file}" > "${tmp}"

  if ! cmp -s "${file}" "${tmp}"; then
    chmod --reference="${file}" "${tmp}"
    chown --reference="${file}" "${tmp}"
    mv "${tmp}" "${file}"
    ufw_blocks_changed=1
  else
    rm -f "${tmp}"
  fi
}

prune_ufw() {
  prune_ufw_allow_rules
  prune_ufw_blocks_file "/etc/ufw/before.rules"
  prune_ufw_blocks_file "/etc/ufw/before6.rules"
  if [[ "${ufw_blocks_changed}" -eq 1 ]]; then
    reload_ufw
  fi
}

select_backend() {
  local ufw_state

  case "${backend_override}" in
    iptables|nftables|ufw)
      printf '%s' "${backend_override}"
      return 0
      ;;
  esac

  if has_cmd ufw; then
    if ! ufw_state="$(read_ufw_state)"; then
      return 1
    fi
    if [[ "${ufw_state}" == "active" ]]; then
      printf '%s' "ufw"
      return 0
    fi
  fi

  if has_cmd iptables || has_cmd ip6tables; then
    printf '%s' "iptables"
    return 0
  fi

  if has_cmd nft; then
    printf '%s' "nftables"
    return 0
  fi

  printf '%s' "none"
}

if [[ "${action}" == "purge" ]]; then
  purge_ufw
  purge_nftables_family ip
  purge_nftables_family ip6
  purge_iptables_bin iptables
  purge_iptables_bin ip6tables
  exit 0
fi

if [[ "${action}" == "prune" ]]; then
  backend="$(select_backend)"
  if [[ "${backend}" != "${expected_backend}" ]]; then
    echo "firewall backend changed during managed-port rebuild (expected ${expected_backend}, found ${backend})" >&2
    exit 1
  fi
  case "${backend}" in
    ufw)
      purge_nftables_family ip
      purge_nftables_family ip6
      purge_iptables_bin iptables
      purge_iptables_bin ip6tables
      prune_ufw
      ;;
    iptables)
      purge_ufw
      purge_nftables_family ip
      purge_nftables_family ip6
      prune_iptables_bin iptables
      prune_iptables_bin ip6tables
      ;;
    nftables)
      purge_ufw
      purge_iptables_bin iptables
      purge_iptables_bin ip6tables
      prune_nftables_family ip
      prune_nftables_family ip6
      ;;
    *)
      echo "no supported firewall backend found for managed-port prune" >&2
      exit 1
      ;;
  esac
  exit 0
fi

if [[ "${action}" == "remove-chain" ]]; then
  case "${listen_port}" in
    ipv4|ip)
      remove_iptables_chain iptables
      remove_nftables_family ip
      ;;
    ipv6|ip6)
      remove_iptables_chain ip6tables
      remove_nftables_family ip6
      ;;
  esac
  exit 0
fi

normalized_ports="$(normalize_ports "${ports_csv}")"
range_count="$(printf '%s\n' "${normalized_ports}" | sed '/^$/d' | wc -l | tr -d '[:space:]')"
if [[ "${range_count:-0}" -gt 128 ]]; then
  echo "too many port ranges: maximum 128" >&2
  exit 1
fi
backend="$(select_backend)"

case "${action}" in
  apply)
    case "${backend}" in
      ufw)
        apply_ufw "${normalized_ports}"
        ;;
      nftables)
        apply_nftables_family ip "${normalized_ports}"
        apply_nftables_family ip6 "${normalized_ports}"
        ;;
      iptables)
        apply_iptables iptables "${normalized_ports}"
        apply_iptables ip6tables "${normalized_ports}"
        ;;
      none)
        echo "no supported firewall backend found" >&2
        exit 1
        ;;
    esac
    ;;
  remove)
    remove_ufw "${normalized_ports}"
    remove_nftables_family ip
    remove_nftables_family ip6
    remove_iptables iptables "${normalized_ports}"
    remove_iptables ip6tables "${normalized_ports}"
    ;;
esac
