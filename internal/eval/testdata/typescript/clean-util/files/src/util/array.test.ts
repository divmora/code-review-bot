import { describe, expect, it } from "vitest";
import { chunk } from "./array";

describe("chunk", () => {
  it("splits into groups", () => {
    expect(chunk([1, 2, 3, 4, 5], 2)).toEqual([[1, 2], [3, 4], [5]]);
  });
  it("handles empty input", () => {
    expect(chunk([], 3)).toEqual([]);
  });
  it("rejects bad sizes", () => {
    expect(() => chunk([1], 0)).toThrow(RangeError);
    expect(() => chunk([1], 1.5)).toThrow(RangeError);
  });
});
