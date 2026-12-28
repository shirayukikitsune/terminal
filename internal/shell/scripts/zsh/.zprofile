# Kitsune Terminal ZSH bootstrap (.zprofile)
if [[ -n "$KITSUNE_ORIG_ZDOTDIR" ]]; then
  _kitsune_user_zdotdir="$KITSUNE_ORIG_ZDOTDIR"
else
  _kitsune_user_zdotdir="$HOME"
fi

if [[ -f "$_kitsune_user_zdotdir/.zprofile" ]]; then
  ZDOTDIR="$_kitsune_user_zdotdir" source "$_kitsune_user_zdotdir/.zprofile"
fi

export ZDOTDIR="$KITSUNE_ZDOTDIR"
