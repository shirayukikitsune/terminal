import { memo, useMemo } from "react";
import { parseAnsi } from "../../utils/ansi";

interface AnsiOutputProps {
  output: string;
  truncated?: boolean;
  wasAltScreen?: boolean;
}

export const AnsiOutput = memo(function AnsiOutput({
  output,
  truncated,
  wasAltScreen,
}: AnsiOutputProps) {
  const spans = useMemo(() => parseAnsi(output), [output]);
  const hasVisibleOutput = useMemo(
    () => spans.some((span) => span.text.trim().length > 0),
    [spans]
  );

  if (!hasVisibleOutput) {
    return (
      <div className="px-3.5 py-2 text-xs font-mono text-slate-500 italic select-none">
        {wasAltScreen
          ? "Interactive fullscreen session completed"
          : "No output"}
      </div>
    );
  }

  return (
    <div className="px-3.5 py-2.5 overflow-x-auto">
      <pre className="m-0 font-mono text-[13px] leading-[1.2] text-slate-200 whitespace-pre-wrap break-words select-text">
        {spans.map((span, idx) =>
          span.style ? (
            <span key={idx} style={span.style}>
              {span.text}
            </span>
          ) : (
            <span key={idx}>{span.text}</span>
          )
        )}
      </pre>
      {truncated && (
        <div className="mt-2 pt-1.5 border-t border-white/5 text-[11px] font-mono text-amber-400/80">
          Output truncated at 512 KB storage limit.
        </div>
      )}
    </div>
  );
});
