# The `alerts` value of a Gatus endpoint for the provider in telegram-notify.nix: the whole request body, per endpoint. Not
# `description`: Gatus panics at start on one with a quote or a backslash, so it cannot hold a line break.
# Gatus sends the same text on failure and on recovery: say where the endpoint is and what to run, not what happened.
{lib}: {
  where,
  next,
}: let
  # Telegram knows &lt; &gt; &amp; and &quot;, not the &apos; of lib.escapeXML.
  esc = lib.replaceStrings ["&" "<" ">"] ["&amp;" "&lt;" "&gt;"];
  quoted = builtins.toJSON "[ENDPOINT_NAME]\n▸ ${esc where}\nДальше: <code>${esc next}</code>";
  # Without the opening quote: the placeholder, filled last, ends inside the JSON string (see telegram-notify.nix).
  rest = builtins.substring 1 (builtins.stringLength quoted - 1) quoted;
in [
  {
    type = "custom";
    provider-override.body = ''{"chat_id":"''${TELEGRAM_CHAT_ID}","parse_mode":"HTML","disable_notification":[ALERT_TRIGGERED_OR_RESOLVED]${rest}}'';
  }
]
