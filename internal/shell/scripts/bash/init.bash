# Kitsune Terminal BASH bootstrap (init.bash)
if [[ -f /etc/profile ]]; then
  source /etc/profile
fi

if [[ -f "$HOME/.bash_profile" ]]; then
  source "$HOME/.bash_profile"
elif [[ -f "$HOME/.bash_login" ]]; then
  source "$HOME/.bash_login"
elif [[ -f "$HOME/.profile" ]]; then
  source "$HOME/.profile"
fi

if [[ -f "$HOME/.bashrc" ]]; then
  source "$HOME/.bashrc"
fi

bind 'set enable-bracketed-paste on' 2>/dev/null || true

PS1=""
PS2=""
PS3=""
PS4=""

_kitsune_urlencode() {
  local str="$1"
  local i char hex out=""
  local LC_ALL=C
  for (( i = 0; i < ${#str}; i++ )); do
    char="${str:i:1}"
    case "$char" in
      [a-zA-Z0-9.~_/-]) out+="$char" ;;
      *)
        printf -v hex '%%%02X' "'$char"
        out+="$hex"
        ;;
    esac
  done
  printf '%s' "$out"
}

_kitsune_prompt_count=0
_kitsune_in_precmd=1
_kitsune_cmd_started=0

_kitsune_debug_trap() {
  if [[ "$_kitsune_in_precmd" == "1" ]]; then
    return
  fi
  if [[ "$_kitsune_cmd_started" == "0" ]]; then
    _kitsune_cmd_started=1
    printf '\033]133;C\007'
  fi
}

_kitsune_precmd() {
  local exit_code=$?
  _kitsune_in_precmd=1

  if (( _kitsune_prompt_count > 0 )); then
    printf '\033]133;D;%s\007' "$exit_code"
  fi
  _kitsune_prompt_count=$(( _kitsune_prompt_count + 1 ))

  local encoded_pwd
  encoded_pwd="$(_kitsune_urlencode "$PWD")"
  printf '\033]7;file://%s%s\007' "${HOSTNAME:-localhost}" "$encoded_pwd"
  printf '\033]133;A\007'

  PS1=""
  PS2=""
  _kitsune_cmd_started=0
  _kitsune_in_precmd=0
}

trap '_kitsune_debug_trap' DEBUG
if [[ -n "$PROMPT_COMMAND" ]]; then
  PROMPT_COMMAND="_kitsune_precmd; $PROMPT_COMMAND"
else
  PROMPT_COMMAND="_kitsune_precmd"
fi
