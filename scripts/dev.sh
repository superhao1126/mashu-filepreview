#!/usr/bin/env bash
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$ROOT_DIR"

ENV_FILE="$ROOT_DIR/.env"
ENV_EXAMPLE="$ROOT_DIR/.env.example"

# Colors (disabled automatically when stdout is not a TTY or NO_COLOR is set)
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
  C_RESET=$'\033[0m'
  C_BOLD=$'\033[1m'
  C_DIM=$'\033[2m'
  C_RED=$'\033[31m'
  C_GREEN=$'\033[32m'
  C_YELLOW=$'\033[33m'
  C_BLUE=$'\033[34m'
  C_CYAN=$'\033[36m'
  C_SEL=$'\033[1;36m'
  C_SEL_BG=$'\033[48;5;236m'
else
  C_RESET="" C_BOLD="" C_DIM="" C_RED="" C_GREEN="" C_YELLOW="" C_BLUE="" C_CYAN="" C_SEL="" C_SEL_BG=""
fi

CURSOR_HIDDEN=0
hide_cursor() {
  if [ -t 1 ] && [ "$CURSOR_HIDDEN" -eq 0 ]; then
    printf '\033[?25l'
    CURSOR_HIDDEN=1
  fi
}
show_cursor() {
  if [ -t 1 ] && [ "$CURSOR_HIDDEN" -eq 1 ]; then
    printf '\033[?25h'
    CURSOR_HIDDEN=0
  fi
}
trap 'show_cursor' EXIT

# Interactive arrow-key menu selector (compatible with macOS Bash 3.2 and Linux Bash 4/5).
# Usage: select_menu <initial_index> "key|label" ...
# Sets MENU_CHOICE (selected key) and MENU_INDEX (selected 0-based index).
MENU_CHOICE=""
MENU_INDEX=0

select_menu() {
  local selected="$1"
  shift
  local items=("$@")
  local count="${#items[@]}"
  local keys=()
  local labels=()
  local i item k lbl

  for ((i = 0; i < count; i++)); do
    item="${items[$i]}"
    keys+=("${item%%|*}")
    labels+=("${item#*|}")
  done

  if [ "$selected" -lt 0 ] || [ "$selected" -ge "$count" ]; then
    selected=0
  fi

  # Non-interactive fallback (e.g. piped stdin)
  if [ ! -t 0 ] || [ ! -t 1 ]; then
    for ((i = 0; i < count; i++)); do
      printf "  %s) %s\n" "${keys[$i]}" "${labels[$i]}"
    done
    printf "\n请选择操作 [%s]: " "${keys[$selected]}"
    local input=""
    read -r input || true
    if [ -z "$input" ]; then
      MENU_INDEX="$selected"
      MENU_CHOICE="${keys[$selected]}"
      return 0
    fi
    MENU_CHOICE="$input"
    MENU_INDEX="$selected"
    for ((i = 0; i < count; i++)); do
      if [ "${keys[$i]}" = "$input" ]; then
        MENU_INDEX="$i"
        break
      fi
    done
    return 0
  fi

  local total_lines=$((count + 2))
  local first_draw=1
  hide_cursor

  while true; do
    if [ "$first_draw" -eq 0 ]; then
      printf '\033[%dA' "$total_lines"
    fi
    first_draw=0

    for ((i = 0; i < count; i++)); do
      k="${keys[$i]}"
      lbl="${labels[$i]}"
      if [ "$i" -eq "$selected" ]; then
        printf '\r\033[K%s%s ❯ %s) %s %s\n' "$C_SEL_BG" "$C_SEL" "$k" "$lbl" "$C_RESET"
      else
        printf '\r\033[K   %s%s)%s %s\n' "$C_DIM" "$k" "$C_RESET" "$lbl"
      fi
    done
    printf '\r\033[K\n'
    printf '\r\033[K%s↑/↓ 切换 · 回车确认 · 直接按数字/q 快捷选择%s\n' "$C_DIM" "$C_RESET"

    local ch=""
    IFS= read -rsn1 ch || { show_cursor; MENU_CHOICE="0"; return 0; }

    # Enter key produces empty string with IFS= read -rsn1
    if [ -z "$ch" ]; then
      show_cursor
      MENU_INDEX="$selected"
      MENU_CHOICE="${keys[$selected]}"
      return 0
    fi

    # Escape sequence (Arrow Up / Down)
    if [ "$ch" = $'\x1b' ]; then
      local seq1="" seq2=""
      if [ "${BASH_VERSINFO[0]:-3}" -ge 4 ]; then
        IFS= read -rsn1 -t 0.05 seq1 || seq1=""
      else
        IFS= read -rsn1 -t 1 seq1 || seq1=""
      fi
      if [ "$seq1" = "[" ] || [ "$seq1" = "O" ]; then
        IFS= read -rsn1 seq2 || seq2=""
        case "$seq2" in
          A) selected=$(( (selected - 1 + count) % count )) ;;
          B) selected=$(( (selected + 1) % count )) ;;
        esac
      elif [ -z "$seq1" ]; then
        # Bare Escape selects last item (0 / back / exit)
        show_cursor
        MENU_INDEX=$((count - 1))
        MENU_CHOICE="${keys[$MENU_INDEX]}"
        return 0
      fi
      continue
    fi

    case "$ch" in
      k|K)
        selected=$(( (selected - 1 + count) % count ))
        continue
        ;;
      j|J)
        selected=$(( (selected + 1) % count ))
        continue
        ;;
      q|Q)
        show_cursor
        MENU_INDEX=$((count - 1))
        MENU_CHOICE="0"
        return 0
        ;;
    esac

    # Instant shortcut by pressing the item's key directly
    for ((i = 0; i < count; i++)); do
      if [ "${keys[$i]}" = "$ch" ]; then
        selected="$i"
        # Redraw highlighted selection before confirming
        printf '\033[%dA' "$total_lines"
        for ((i = 0; i < count; i++)); do
          k="${keys[$i]}"
          lbl="${labels[$i]}"
          if [ "$i" -eq "$selected" ]; then
            printf '\r\033[K%s%s ❯ %s) %s %s\n' "$C_SEL_BG" "$C_SEL" "$k" "$lbl" "$C_RESET"
          else
            printf '\r\033[K   %s%s)%s %s\n' "$C_DIM" "$k" "$C_RESET" "$lbl"
          fi
        done
        printf '\r\033[K\n'
        printf '\r\033[K%s↑/↓ 切换 · 回车确认 · 直接按数字/q 快捷选择%s\n' "$C_DIM" "$C_RESET"
        show_cursor
        MENU_INDEX="$selected"
        MENU_CHOICE="${keys[$selected]}"
        return 0
      fi
    done
  done
}

info()  { printf "%s▸ %s%s\n" "$C_CYAN" "$1" "$C_RESET"; }
ok()    { printf "%s✓ %s%s\n" "$C_GREEN" "$1" "$C_RESET"; }
warn()  { printf "%s! %s%s\n" "$C_YELLOW" "$1" "$C_RESET"; }
err()   { printf "%s✗ %s%s\n" "$C_RED" "$1" "$C_RESET"; }

pause_enter() {
  printf "\n%s按回车键返回主菜单...%s" "$C_DIM" "$C_RESET"
  read -r _
}

mask_sensitive() {
  local key="$1" val="$2"
  local upper
  upper="$(printf "%s" "$key" | tr '[:lower:]' '[:upper:]')"
  case "$upper" in
    *KEY*|*SECRET*|*TOKEN*|*PASSWORD*|*PASS*)
      if [ -z "$val" ]; then
        printf "(empty)"
      else
        printf "***"
      fi
      ;;
    *)
      printf "%s" "$val"
      ;;
  esac
}

# Read current value of a key from .env (ignores commented lines)
read_env_value() {
  local target="$1"
  [ -f "$ENV_FILE" ] || return 0
  awk -v k="$target" '
    BEGIN { FS="=" }
    /^[[:space:]]*#/ || /^[[:space:]]*$/ { next }
    {
      line = $0
      sub(/^[[:space:]]*(export[[:space:]]+)?/, "", line)
      idx = index(line, "=")
      if (idx == 0) next
      key = substr(line, 1, idx - 1)
      gsub(/[[:space:]]+$/, "", key)
      if (key == k) {
        val = substr(line, idx + 1)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", val)
        sub(/[[:space:]]+#.*$/, "", val)
        if ((substr(val,1,1)=="\"" && substr(val,length(val),1)=="\"") ||
            (substr(val,1,1)=="\x27" && substr(val,length(val),1)=="\x27")) {
          val = substr(val, 2, length(val) - 2)
        }
        found = val
      }
    }
    END { if (found != "") print found }
  ' "$ENV_FILE"
}

# Set or update a key in .env (uncomments matching "# KEY=..." if present, else appends)
set_env_value() {
  local target="$1" value="$2"
  if [ ! -f "$ENV_FILE" ]; then
    if [ -f "$ENV_EXAMPLE" ]; then
      cp "$ENV_EXAMPLE" "$ENV_FILE"
    else
      : > "$ENV_FILE"
    fi
  fi

  local tmp
  tmp="$(mktemp "${TMPDIR:-/tmp}/file-preview-env.XXXXXX")"
  awk -v k="$target" -v v="$value" '
    BEGIN { updated = 0 }
    {
      raw = $0
      trimmed = raw
      sub(/^[[:space:]]*#?[[:space:]]*(export[[:space:]]+)?/, "", trimmed)
      idx = index(trimmed, "=")
      if (idx > 0) {
        key = substr(trimmed, 1, idx - 1)
        gsub(/[[:space:]]+$/, "", key)
        if (key == k && !updated) {
          print k "=" v
          updated = 1
          next
        }
      }
      print raw
    }
    END {
      if (!updated) {
        print k "=" v
      }
    }
  ' "$ENV_FILE" > "$tmp" && mv "$tmp" "$ENV_FILE"
}

print_env_summary() {
  if [ ! -f "$ENV_FILE" ]; then
    printf "  %s.env%s         %s未创建（将使用 config.json 或默认值）%s\n" "$C_DIM" "$C_RESET" "$C_YELLOW" "$C_RESET"
    return
  fi
  local active_lines
  active_lines="$(awk '
    /^[[:space:]]*#/ || /^[[:space:]]*$/ { next }
    {
      line = $0
      sub(/^[[:space:]]*(export[[:space:]]+)?/, "", line)
      idx = index(line, "=")
      if (idx > 0) print line
    }
  ' "$ENV_FILE")"
  if [ -z "$active_lines" ]; then
    printf "  %s.env%s         %s存在（全部已注释，使用默认值）%s\n" "$C_DIM" "$C_RESET" "$C_DIM" "$C_RESET"
  else
    printf "  %s.env%s         %s已启用以下项：%s\n" "$C_DIM" "$C_RESET" "$C_GREEN" "$C_RESET"
    while IFS= read -r line; do
      [ -z "$line" ] && continue
      local k="${line%%=*}"
      local v="${line#*=}"
      k="$(printf "%s" "$k" | tr -d '[:space:]')"
      v="$(mask_sensitive "$k" "$v")"
      printf "               %s%s%s=%s\n" "$C_CYAN" "$k" "$C_RESET" "$v"
    done <<EOF
$active_lines
EOF
  fi
}

print_banner() {
  clear 2>/dev/null || true
  printf "%s==================================================%s\n" "$C_BLUE" "$C_RESET"
  printf "%s  麻薯文件预览服务 · 本地交互式启动台%s\n" "$C_BOLD" "$C_RESET"
  printf "%s==================================================%s\n" "$C_BLUE" "$C_RESET"

  if [ -f "$ROOT_DIR/frontend/node_modules/pdfjs-dist/build/pdf.min.mjs" ]; then
    printf "  %sPDF.js%s       %s✓ 已安装%s\n" "$C_DIM" "$C_RESET" "$C_GREEN" "$C_RESET"
  else
    printf "  %sPDF.js%s       %s✗ 未安装（启动时将自动提示安装）%s\n" "$C_DIM" "$C_RESET" "$C_YELLOW" "$C_RESET"
  fi

  print_env_summary
  printf "%s--------------------------------------------------%s\n" "$C_DIM" "$C_RESET"
}

ensure_prereqs() {
  if [ ! -f "$ROOT_DIR/frontend/node_modules/pdfjs-dist/build/pdf.min.mjs" ]; then
    warn "未检测到 PDF.js 依赖（frontend/node_modules/pdfjs-dist）。"
    printf "是否立即执行 pnpm 安装前端依赖？[Y/n]: "
    read -r ans
    case "${ans:-Y}" in
      y|Y|yes|YES)
        install_frontend_deps || return 1
        ;;
      *)
        err "已取消启动。"
        return 1
        ;;
    esac
  fi
  return 0
}

# Run a foreground command where Ctrl+C stops only the child and returns to menu
run_foreground() {
  local old_trap
  old_trap="$(trap -p INT)"
  trap '' INT
  "$@" &
  local child=$!
  # Forward SIGINT to child process
  trap 'kill -INT "$child" 2>/dev/null || true' INT
  wait "$child"
  local status=$?
  if [ -n "$old_trap" ]; then
    eval "$old_trap"
  else
    trap - INT
  fi
  return $status
}

start_service() {
  ensure_prereqs || return
  printf "\n"
  info "正在启动预览服务（按 Ctrl+C 停止并返回菜单）..."
  printf "\n"
  run_foreground env "$@" go run ./backend/cmd/file-preview
  local code=$?
  printf "\n"
  if [ "$code" -eq 0 ] || [ "$code" -eq 130 ]; then
    ok "服务已停止。"
  else
    warn "服务已退出（退出码：$code）。"
  fi
}

start_custom_temp() {
  ensure_prereqs || return
  printf "\n%s输入本次启动的临时覆盖参数（直接回车保留 .env / 默认值）：%s\n" "$C_BOLD" "$C_RESET"

  local cur_listen cur_level cur_format cur_cache_mb cur_cleanup cur_workers
  cur_listen="$(read_env_value PREVIEW_LISTEN)"
  cur_level="$(read_env_value PREVIEW_LOG_LEVEL)"
  cur_format="$(read_env_value PREVIEW_LOG_FORMAT)"
  cur_cache_mb="$(read_env_value PREVIEW_CACHE_MAX_MB)"
  cur_cleanup="$(read_env_value PREVIEW_CACHE_CLEANUP_MINUTES)"
  cur_workers="$(read_env_value PREVIEW_WORKERS)"

  printf "监听地址 [%s]: " "${cur_listen:-127.0.0.1:7788}"
  read -r in_listen
  printf "日志级别 (debug/info/warn/error) [%s]: " "${cur_level:-info}"
  read -r in_level
  printf "日志格式 (text/json) [%s]: " "${cur_format:-text}"
  read -r in_format
  printf "缓存配额 MiB (0=关闭) [%s]: " "${cur_cache_mb:-10240}"
  read -r in_cache_mb
  printf "缓存清理周期 分钟 [%s]: " "${cur_cleanup:-30}"
  read -r in_cleanup
  printf "转换并发数 (1~8) [%s]: " "${cur_workers:-1}"
  read -r in_workers

  local overrides=()
  [ -n "$in_listen" ]   && overrides+=("PREVIEW_LISTEN=$in_listen")
  [ -n "$in_level" ]    && overrides+=("PREVIEW_LOG_LEVEL=$in_level")
  [ -n "$in_format" ]   && overrides+=("PREVIEW_LOG_FORMAT=$in_format")
  [ -n "$in_cache_mb" ] && overrides+=("PREVIEW_CACHE_MAX_MB=$in_cache_mb")
  [ -n "$in_cleanup" ]  && overrides+=("PREVIEW_CACHE_CLEANUP_MINUTES=$in_cleanup")
  [ -n "$in_workers" ]  && overrides+=("PREVIEW_WORKERS=$in_workers")

  if [ "${#overrides[@]}" -gt 0 ]; then
    start_service "${overrides[@]}"
  else
    start_service
  fi
}

configure_dotenv_wizard() {
  printf "\n%s=== 配置 .env 文件 ===%s\n" "$C_BOLD" "$C_RESET"
  if [ ! -f "$ENV_FILE" ]; then
    if [ -f "$ENV_EXAMPLE" ]; then
      cp "$ENV_EXAMPLE" "$ENV_FILE"
      ok "已从 .env.example 生成 .env"
    else
      : > "$ENV_FILE"
      ok "已创建空的 .env"
    fi
  fi

  printf "请选择操作：\n"
  select_menu 0 \
    "1|交互式修改常用项（自动写入 .env）" \
    "2|用编辑器打开 .env（${EDITOR:-vi}）" \
    "3|查看当前 .env 内容（密钥脱敏）" \
    "0|返回"
  local sub="$MENU_CHOICE"

  case "$sub" in
    1)
      printf "\n%s直接回车表示保持原值不改：%s\n" "$C_DIM" "$C_RESET"
      local keys=(
        "PREVIEW_LISTEN|监听地址|127.0.0.1:7788"
        "PREVIEW_LOG_LEVEL|日志级别(debug/info/warn/error)|info"
        "PREVIEW_LOG_FORMAT|日志格式(text/json)|text"
        "PREVIEW_WORKERS|转换并发数(1-8)|1"
        "PREVIEW_MAX_UPLOAD_MIB|单文件上限MiB(1-100)|50"
        "PREVIEW_CACHE_MAX_MB|缓存配额MiB(0关闭)|10240"
        "PREVIEW_CACHE_CLEANUP_MINUTES|清理周期分钟(1-1440)|30"
        "PREVIEW_SOURCE_HOSTS|允许下载域名/IP(空格分隔)|"
      )
      local item k label def cur shown val
      for item in "${keys[@]}"; do
        IFS='|' read -r k label def <<EOF
$item
EOF
        cur="$(read_env_value "$k")"
        if [ -n "$cur" ]; then
          shown="$(mask_sensitive "$k" "$cur")"
        elif [ -n "$def" ]; then
          shown="默认:$def"
        else
          shown="未设置"
        fi
        printf "  %s (%s) [%s]: " "$label" "$k" "$shown"
        read -r val
        if [ -n "$val" ]; then
          set_env_value "$k" "$val"
          ok "已更新 $k"
        fi
      done
      ok ".env 配置已保存。"
      ;;
    2)
      "${EDITOR:-vi}" "$ENV_FILE"
      ;;
    3)
      printf "\n"
      while IFS= read -r line; do
        case "$line" in
          ""|\#*)
            printf "%s%s%s\n" "$C_DIM" "$line" "$C_RESET"
            ;;
          *=*)
            local k="${line%%=*}"
            local v="${line#*=}"
            local kclean="${k#export }"
            kclean="$(printf "%s" "$kclean" | tr -d '[:space:]')"
            printf "%s%s%s=%s\n" "$C_CYAN" "$k" "$C_RESET" "$(mask_sensitive "$kclean" "$v")"
            ;;
          *)
            printf "%s\n" "$line"
            ;;
        esac
      done < "$ENV_FILE"
      ;;
    *) ;;
  esac
}

install_frontend_deps() {
  info "正在安装前端 PDF.js 依赖..."
  pnpm --dir frontend install --frozen-lockfile --no-optional --ignore-scripts
}

run_checks() {
  printf "\n"
  info "1/3 执行 go vet ./..."
  go vet ./... || { err "go vet 失败"; return 1; }
  info "2/3 执行 go test -race ./..."
  go test -race ./... || { err "go test 失败"; return 1; }
  info "3/3 执行前端脚本语法检查"
  pnpm --dir frontend run check || { err "前端检查失败"; return 1; }
  ok "全部检查与测试通过！"
}

clean_local_data() {
  printf "\n%s=== 清理本地数据 ===%s\n" "$C_BOLD" "$C_RESET"
  select_menu 0 \
    "1|仅清理日志（data/logs）" \
    "2|清理全部缓存与数据库（data/ 目录）" \
    "0|取消"
  local sub="$MENU_CHOICE"
  case "$sub" in
    1)
      rm -rf "$ROOT_DIR/data/logs"
      ok "已清理 data/logs"
      ;;
    2)
      printf "确认删除整个 %s/data 目录？[y/N]: " "$ROOT_DIR"
      read -r confirm
      case "${confirm:-N}" in
        y|Y|yes|YES)
          rm -rf "$ROOT_DIR/data"
          ok "已清理 data/ 目录"
          ;;
        *)
          warn "已取消。"
          ;;
      esac
      ;;
    *) ;;
  esac
}

# Optional non-interactive subcommand shortcuts
case "${1:-}" in
  start)   start_service; exit $? ;;
  debug)   start_service PREVIEW_LOG_LEVEL=debug PREVIEW_LOG_FORMAT=text; exit $? ;;
  cache)   start_service PREVIEW_LOG_LEVEL=debug PREVIEW_LOG_FORMAT=text PREVIEW_CACHE_MAX_MB=5 PREVIEW_CACHE_CLEANUP_MINUTES=1; exit $? ;;
  test)    run_checks; exit $? ;;
  "")      ;;
  *)
    printf "用法: %s [start|debug|cache|test]\n" "$0"
    printf "无参数运行时进入交互式菜单。\n"
    exit 1
    ;;
esac

# Interactive main loop
MAIN_MENU_IDX=0
while true; do
  print_banner
  select_menu "$MAIN_MENU_IDX" \
    "1|启动服务（使用当前 .env 配置）" \
    "2|调试模式启动（debug + 彩色文本日志）" \
    "3|缓存清理测试启动（5 MiB 配额 + 1 分钟清理 + debug）" \
    "4|自定义临时参数启动（不修改 .env）" \
    "5|配置 / 查看 .env 文件" \
    "6|运行全量校验与测试（go vet + test -race + 前端检查）" \
    "7|清理本地日志或缓存数据" \
    "0|退出"
  MAIN_MENU_IDX="$MENU_INDEX"
  choice="$MENU_CHOICE"

  case "$choice" in
    1)
      start_service
      pause_enter
      ;;
    2)
      start_service PREVIEW_LOG_LEVEL=debug PREVIEW_LOG_FORMAT=text
      pause_enter
      ;;
    3)
      start_service PREVIEW_LOG_LEVEL=debug PREVIEW_LOG_FORMAT=text PREVIEW_CACHE_MAX_MB=5 PREVIEW_CACHE_CLEANUP_MINUTES=1
      pause_enter
      ;;
    4)
      start_custom_temp
      pause_enter
      ;;
    5)
      configure_dotenv_wizard
      pause_enter
      ;;
    6)
      run_checks
      pause_enter
      ;;
    7)
      clean_local_data
      pause_enter
      ;;
    0|q|Q)
      printf "已退出。\n"
      exit 0
      ;;
    *)
      warn "无效选项：$choice"
      sleep 1
      ;;
  esac
done
