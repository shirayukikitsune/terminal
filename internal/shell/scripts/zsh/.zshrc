# Kitsune Terminal ZSH bootstrap (.zshrc)
# Restore user's ZDOTDIR before sourcing their ~/.zshrc so frameworks work normally.
if [[ -n "$KITSUNE_ORIG_ZDOTDIR" ]]; then
  export ZDOTDIR="$KITSUNE_ORIG_ZDOTDIR"
  _kitsune_user_zdotdir="$KITSUNE_ORIG_ZDOTDIR"
else
  unset ZDOTDIR
  _kitsune_user_zdotdir="$HOME"
fi

if [[ -f "$_kitsune_user_zdotdir/.zshrc" ]]; then
  source "$_kitsune_user_zdotdir/.zshrc"
fi

# Clean prompt and terminal behavior for block-based input
PROMPT=""
RPROMPT=""
PROMPT2=""
PROMPT3=""
RPS1=""
RPS2=""
PS1=""
PS2=""
setopt NO_PROMPT_SP 2>/dev/null || true
setopt NO_BEEP 2>/dev/null || true
unsetopt PROMPT_CR 2>/dev/null || true

# URL-encode a path for OSC 7
_kitsune_urlencode() {
  local str="$1"
  local i char hex out=""
  local LC_ALL=C
  for (( i = 1; i <= ${#str}; i++ )); do
    char="${str[i]}"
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
_kitsune_last_status=0

_kitsune_capture_status() {
  _kitsune_last_status=$?
}

_kitsune_preexec() {
  printf '\033]133;C\007'
}

_kitsune_precmd() {
  local exit_code="$_kitsune_last_status"
  if (( _kitsune_prompt_count > 0 )); then
    printf '\033]133;D;%s\007' "$exit_code"
  fi
  _kitsune_prompt_count=$(( _kitsune_prompt_count + 1 ))

  local encoded_pwd
  encoded_pwd="$(_kitsune_urlencode "$PWD")"
  printf '\033]7;file://%s%s\007' "${HOST:-localhost}" "$encoded_pwd"
  printf '\033]133;A\007'

  # Re-assert empty prompts in case a theme hook modified them
  PROMPT=""
  RPROMPT=""
  PS1=""
  RPS1=""
}

autoload -Uz add-zsh-hook
add-zsh-hook preexec _kitsune_preexec
# Prepend status capture so it runs before any other precmd hooks
precmd_functions=(_kitsune_capture_status "${precmd_functions[@]}")
# Append emitter so OSC 133;A is sent after all precmd hooks complete
precmd_functions+=("_kitsune_precmd")
