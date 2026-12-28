export function formatDuration(ms: number): string {
  if (!ms || ms < 0) return "0ms";
  if (ms < 1000) return `${ms}ms`;
  const secs = ms / 1000;
  if (secs < 60) return `${secs.toFixed(secs < 10 ? 2 : 1)}s`;
  const mins = Math.floor(secs / 60);
  const remSecs = Math.round(secs % 60);
  if (mins < 60) return `${mins}m ${remSecs}s`;
  const hrs = Math.floor(mins / 60);
  const remMins = mins % 60;
  return `${hrs}h ${remMins}m`;
}

export function formatTime(epochMs: number): string {
  if (!epochMs) return "";
  try {
    return new Date(epochMs).toLocaleTimeString([], {
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
    });
  } catch {
    return "";
  }
}

export function shortenPath(fullPath: string): string {
  if (!fullPath) return "~";
  // Replace /Users/<name> or /home/<name> with ~
  const homeMatch = fullPath.match(/^\/(?:Users|home)\/[^/]+(\/.*)?$/);
  const withTilde = homeMatch ? `~${homeMatch[1] ?? ""}` : fullPath;
  const parts = withTilde.split("/").filter(Boolean);
  if (parts.length <= 3) return withTilde;
  return `${parts[0]}/…/${parts.slice(-2).join("/")}`;
}

export function shellDisplayName(shellPath: string): string {
  if (!shellPath) return "zsh";
  const idx = shellPath.lastIndexOf("/");
  return idx >= 0 ? shellPath.slice(idx + 1) : shellPath;
}
