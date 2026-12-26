import { describe, expect, it } from "vitest";
import { CONNECT_ERRORS, returnFrom } from "@/lib/connectReturn";

describe("returnFrom", () => {
  it("is for the connector the return address names", () => {
    const made = { connector: "salesforce", connection: "c1" };
    expect(returnFrom(made, "salesforce")).toEqual({ status: "connected" });
    expect(returnFrom(made, "notion")).toBeUndefined();
    expect(returnFrom({ connection: "c1" }, "notion")).toBeUndefined();
  });

  it("says why there is no connection, in our own words", () => {
    const from = (error: string) =>
      returnFrom({ connector: "notion", error }, "notion");
    expect(from("cancelled")).toEqual({ status: "cancelled" });
    expect(from("denied")).toEqual({
      status: "failed",
      message: CONNECT_ERRORS.denied,
    });
    for (const unknown of ["", "Call this number", "toString"]) {
      expect(from(unknown)).toEqual({
        status: "failed",
        message: CONNECT_ERRORS.failed,
      });
    }
  });

  it("is nothing when nobody comes back", () => {
    expect(returnFrom(undefined, "notion")).toBeUndefined();
    // A setup's notice names a connector too.
    expect(returnFrom({ connector: "notion" }, "notion")).toBeUndefined();
  });
});
