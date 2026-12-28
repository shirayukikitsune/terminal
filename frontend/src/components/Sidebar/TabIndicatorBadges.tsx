import {
  Activity,
  AlertCircle,
  Bot,
  Check,
  Clock,
  Coins,
  Cpu,
  Gauge,
  GitBranch,
  RefreshCw,
  Sparkles,
  Terminal,
  type LucideIcon,
} from "lucide-react";
import {
  BadgeTone,
  type IndicatorBadge,
} from "../../../bindings/kitsune.com.br/terminal/internal/tabplugin/models";
import { Tooltip } from "../common/Tooltip";

const ICON_MAP: Record<string, LucideIcon> = {
  activity: Activity,
  alert: AlertCircle,
  bot: Bot,
  check: Check,
  clock: Clock,
  coins: Coins,
  cpu: Cpu,
  gauge: Gauge,
  "git-branch": GitBranch,
  refresh: RefreshCw,
  sparkles: Sparkles,
  terminal: Terminal,
};

function toneClasses(tone?: BadgeTone): string {
  switch (tone) {
    case BadgeTone.BadgeToneAccent:
      return "bg-orange-500/15 text-orange-300 border-orange-500/30";
    case BadgeTone.BadgeToneSuccess:
      return "bg-emerald-500/12 text-emerald-300 border-emerald-500/25";
    case BadgeTone.BadgeToneWarning:
      return "bg-amber-500/18 text-amber-200 border-amber-400/35";
    case BadgeTone.BadgeToneDanger:
      return "bg-rose-500/15 text-rose-300 border-rose-500/30";
    case BadgeTone.BadgeToneInfo:
      return "bg-sky-500/15 text-sky-300 border-sky-400/30";
    case BadgeTone.BadgeToneNeutral:
    default:
      return "bg-white/[0.05] text-slate-300 border-white/[0.08]";
  }
}

interface TabIndicatorBadgesProps {
  badges: IndicatorBadge[];
  fallbackTooltip?: string;
}

export function TabIndicatorBadges({
  badges,
  fallbackTooltip,
}: TabIndicatorBadgesProps) {
  if (!badges || badges.length === 0) {
    return null;
  }

  return (
    <div className="flex flex-wrap items-center gap-1 mt-1.5">
      {badges.map((badge, idx) => {
        const Icon = badge.icon ? ICON_MAP[badge.icon] : undefined;
        return (
          <Tooltip
            key={badge.id || `${badge.label}-${idx}`}
            content={badge.tooltip || fallbackTooltip || undefined}
            placement="right"
          >
            <span
              className={`inline-flex items-center gap-1 px-1.5 py-[1px] rounded text-[10px] font-medium leading-[14px] border max-w-full truncate ${toneClasses(
                badge.tone
              )}`}
            >
              {Icon && <Icon className="w-2.5 h-2.5 shrink-0" />}
              <span className="truncate">{badge.label}</span>
            </span>
          </Tooltip>
        );
      })}
    </div>
  );
}
