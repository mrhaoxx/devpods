import { describe, expect, it } from "vitest";
import { fireEvent, screen } from "@testing-library/react";
import { renderWithProviders } from "../../../test/render";
import type { NodeChoice, ReservationRules } from "../../../data/api";
import { ReserveDialog } from "./ReserveDialog";

const rules: ReservationRules = { granularitySeconds: 600, maxDurationSeconds: 0, maxAdvanceSeconds: 0, clearNoticeSeconds: 0, timezone: "Asia/Shanghai", now: "2026-12-23T02:00:00Z" };
const node: NodeChoice = {
  name: "n1",
  ready: true,
  cpu: { allocatable: 64, allocated: 0 },
  mem: { allocatable: 1, allocated: 0 },
  gpuTotal: 8,
  gpuUsed: 0,
  reservable: true,
} as NodeChoice;

describe("ReserveDialog", () => {
  // a time cleared is said to be missing: the form does not throw
  it("says a cleared end is missing", () => {
    const now = Date.parse(rules.now);
    renderWithProviders(
      <ReserveDialog draft={{ node: "n1", start: now + 3_600_000, end: now + 7_200_000 }} nodes={[node]} blocks={[]} rules={rules} now={now} forOthers={false} partialIn={() => false} onClose={() => {}} />,
    );
    fireEvent.change(screen.getByLabelText("结束"), { target: { value: "" } });
    expect(screen.getByText("请填写开始和结束时间")).toBeTruthy();
    expect((screen.getByRole("button", { name: "预约" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
