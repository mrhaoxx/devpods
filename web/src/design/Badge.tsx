import type { ReactNode } from "react";

export type Tone = "neutral" | "accent" | "run" | "warm" | "fail" | "idle";
const tones: Record<Tone, string> = {
  neutral: "bg-sunk text-muted",
  accent: "bg-accent-soft text-accent",
  run: "bg-run-soft text-run",
  warm: "bg-warm-soft text-warm",
  fail: "bg-fail-soft text-fail",
  idle: "bg-idle-soft text-idle",
};

const sizes = { sm: "h-[18px] px-1.5 text-[11px]", md: "h-6 px-2 text-[13px]" };

export function Badge({ tone = "neutral", size = "sm", children, title }: { tone?: Tone; size?: keyof typeof sizes; children: ReactNode; title?: string }) {
  return (
    <span title={title} className={`inline-flex items-center rounded font-medium whitespace-nowrap ${sizes[size]} ${tones[tone]}`}>
      {children}
    </span>
  );
}
