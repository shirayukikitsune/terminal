# Kitsune Terminal ZSH bootstrap (.zshenv)
# Preserve original ZDOTDIR while loading user's .zshenv, then keep ours for .zshrc.
if [[ -n "$KITSUNE_ORIG_ZDOTDIR" ]]; then
  _kitsune_user_zdotdir="$KITSUNE_ORIG_ZDOTDIR"
else
  _kitsune_user_zdotdir="$HOME"
fi

if [[ -f "$_kitsune_user_zdotdir/.zshenv" ]]; then
  ZDOTDIR="$_kitsune_user_zdotdir" source "$_kitsune_user_zdotdir/.zshenv"
fi

export ZDOTDIR="$KITSUNE_ZDOTDIR"
