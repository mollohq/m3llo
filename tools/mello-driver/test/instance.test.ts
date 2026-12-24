// How the driver finds an app that restarted itself: by `--instance <name>`
// in the process command line (src/app.ts, pidsWithInstance). On Windows the
// lines come from WMI, with the program path in quotes.
// Run: node --test "tools/mello-driver/test/*.test.ts"

import assert from "node:assert/strict";
import { test } from "node:test";

import { pidsWithInstance } from "../src/app.ts";

const exe = '"C:\\Users\\bob\\dev\\m3llo-dev\\mello\\target\\debug\\mello.exe"';

test("the restarted app is found by its instance on a Windows command line", () => {
  const lines = [
    `4120\t${exe} --instance e2e-9401-lena`,
    `5332\t${exe} mello://join/ABCD --instance e2e-9401-lena --loopback`,
    "",
  ].join("\r\n");
  assert.deepEqual(pidsWithInstance(lines, "e2e-9401-lena"), [4120, 5332]);
});

test("another instance with the same start does not match", () => {
  const lines = [`7000\t${exe} --instance e2e-9401-lena2`, `7001\t${exe} --instance e2e-9401-bob`].join("\n");
  assert.deepEqual(pidsWithInstance(lines, "e2e-9401-lena"), []);
});

test("an instance value in quotes matches", () => {
  assert.deepEqual(pidsWithInstance(`88\t${exe} --instance "e2e-9401-lena"`, "e2e-9401-lena"), [88]);
});

test("a line with no pid or no tab does not match", () => {
  assert.deepEqual(pidsWithInstance(`x\t${exe} --instance a\n--instance a`, "a"), []);
});

test("a character with a meaning in a pattern matches as itself", () => {
  assert.deepEqual(pidsWithInstance("9\tmello --instance a.b\n10\tmello --instance axb", "a.b"), [9]);
});
