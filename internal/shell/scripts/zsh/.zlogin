# Kitsune Terminal ZSH bootstrap (.zlogin)
if [[ -n "$KITSUNE_ORIG_ZDOTDIR" ]]; then
  _kitsune_user_zdotdir="$KITSUNE_ORIG_ZDOTDIR"
else
  _kitsune_user_zdotdir="$HOME"
fi

if [[ -f "$_kitsune_user_zdotdir/.zlogin" ]]; then
  source "$_kitsune_user_zdotdir/.zlogin"
fi
