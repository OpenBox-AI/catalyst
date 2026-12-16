import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { bytesLabel, isStorageConfig, isStorageEmpty, isStorageRestore, isStorageStatus } from "./storage-types";

const golden = (name: string): unknown => JSON.parse(readFileSync(join(__dirname, "__fixtures__", `storage__${name}.json.golden`), "utf8"));

describe("storage documents", () => {
  it("accepts the CLI's goldens", () => {
    expect(isStorageStatus(golden("status"))).toBe(true);
    expect(isStorageStatus(golden("status-open"))).toBe(true);
    expect(isStorageRestore(golden("restore"))).toBe(true);
    expect(isStorageEmpty(golden("empty"))).toBe(true);
    expect(isStorageConfig(golden("config"))).toBe(true);
  });

  it("refuses a status whose items or sessions are not the CLI's shape", () => {
    const status = golden("status") as { trash: Record<string, unknown>[]; sessions: Record<string, unknown>[]; config: Record<string, unknown> };
    const broken = [
      { ...status, schema_version: 2 },
      { ...status, trash: [{ ...status.trash[0], id: "../../etc" }] },
      { ...status, trash: [{ ...status.trash[0], bytes: -1 }] },
      { ...status, sessions: [{ ...status.sessions[0], key: "NOT-A-KEY" }] },
      { ...status, config: { ...status.config, retention_days: 0 } },
      { ...status, trash: undefined },
    ];
    for (const doc of broken) expect(isStorageStatus(doc)).toBe(false);
  });

  it("names sizes the way Finder does", () => {
    expect(bytesLabel(0)).toBe("0 bytes");
    expect(bytesLabel(1)).toBe("1 byte");
    expect(bytesLabel(999)).toBe("999 bytes");
    expect(bytesLabel(4_200_000)).toBe("4.2 MB");
    expect(bytesLabel(250_000_000)).toBe("250 MB");
    expect(bytesLabel(1_300_000_000)).toBe("1.3 GB");
  });
});
