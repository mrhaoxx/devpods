import { describe, expect, it } from "vitest";
import { modesEnabled, modesInUse, reservationModes } from "./index";
import { parentOf } from "../../lib/upLevel";

describe("reservation modes", () => {
  it("credit's pages", () => {
    expect(reservationModes.credit.pages.map((p) => p.path)).toEqual(["reservations/credit", "reservations/credit/mine", "admin/reservations/credit"]);
    expect(reservationModes.credit.pages.filter((p) => p.admin).map((p) => p.path)).toEqual(["admin/reservations/credit"]);
  });
  it("modes named by the console, known ones only", () => {
    const me = { features: { pubkeySelfService: true, kore: false, passwordAuth: false, reservationModes: ["credit", "other"], reservationModesEnabled: [] } };
    expect(modesInUse(me)).toEqual([reservationModes.credit]);
    expect(modesEnabled(me)).toEqual([]);
  });
  it("up a level from credit's pages", () => {
    expect(parentOf("/reservations/credit/mine")).toBe("/reservations/credit");
    expect(parentOf("/admin/reservations/credit")).toBe("/admin");
  });
});
