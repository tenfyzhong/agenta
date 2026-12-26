import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const build = fileURLToPath(new URL("../../.github/scripts/build-agenta-bottle.sh", import.meta.url));
const manifest = fileURLToPath(new URL("../../.github/scripts/agenta-bottles.mjs", import.meta.url));
const rootURL = "https://github.com/tenfyzhong/agenta/releases/download/v1.2.3";
const nativeTags = ["arm64_linux", "arm64_sequoia", "x86_64_linux"];

function temp(t) {
    const directory = mkdtempSync(join(tmpdir(), "agenta bottle "));
    t.after(() => rmSync(directory, { recursive: true, force: true }));
    return directory;
}

function fixture(t, { installed = false, fail = "" } = {}) {
    const directory = temp(t);
    const tap = join(directory, "tap");
    const cellar = join(directory, "cellar");
    const output = join(directory, "bottles");
    const prepared = join(directory, "prepared.rb");
    const installedFormula = join(tap, "Formula", "agenta.rb");
    const keg = join(cellar, "agenta");
    const journal = join(directory, "commands");
    const fake = join(directory, "fake brew");
    mkdirSync(join(tap, "Formula"), { recursive: true });
    mkdirSync(join(cellar, "bin"), { recursive: true });
    mkdirSync(output);
    writeFileSync(prepared, "prepared", "utf8");
    writeFileSync(installedFormula, "previous", "utf8");
    writeFileSync(journal, "", "utf8");
    if (installed) writeFileSync(keg, "");
    writeFileSync(join(cellar, "bin", "agenta"), "#!/bin/sh\n/bin/echo 1.2.3\n", { mode: 0o755 });
    writeFileSync(fake, String.raw`#!/usr/bin/env node
const { appendFileSync, existsSync, readFileSync, unlinkSync, writeFileSync } = require("node:fs");
const args = process.argv.slice(2);
const [name] = args;
const { TEST_TAP, TEST_CELLAR, TEST_KEG, TEST_JOURNAL, TEST_FORMULA, TEST_FAIL } = process.env;
appendFileSync(TEST_JOURNAL, JSON.stringify(args) + "\n");
if (name === "--repository") console.log(TEST_TAP);
else if (name === "--prefix") console.log(TEST_CELLAR);
else if (name === "list") process.exit(existsSync(TEST_KEG) ? 0 : 1);
else if (name === "uninstall") unlinkSync(TEST_KEG);
else if (name === "install") {
    if (readFileSync(TEST_FORMULA, "utf8") !== "prepared") process.exit(99);
    writeFileSync(TEST_KEG, "");
}
else if (name === "bottle") {
    writeFileSync("agenta--1.2.3.arm64_sequoia.bottle.tar.gz", "bottle");
    writeFileSync("agenta--1.2.3.arm64_sequoia.bottle.json", "{}");
}
else if (name === TEST_FAIL) process.exit(17);
`, { mode: 0o755 });
    const run = () => spawnSync("/bin/bash", [build], {
        cwd: output,
        env: {
            ...process.env,
            FORMULA_PATH: prepared, TAP_NAME: "tenfyzhong/tap", RELEASE_TAG: "v1.2.3",
            BOTTLE_ROOT_URL: rootURL, BREW: fake,
            TEST_TAP: tap, TEST_CELLAR: cellar, TEST_KEG: keg, TEST_JOURNAL: journal,
            TEST_FORMULA: installedFormula, TEST_FAIL: fail,
        },
        encoding: "utf8",
    });
    const operations = () => readFileSync(journal, "utf8").trim().split("\n").map(line => JSON.parse(line));
    return { run, operations, output, installedFormula, keg };
}

test("builds native bottle, tests exported bytes, restores tap and normalizes filename", (t) => {
    const f = fixture(t);
    const run = f.run();
    assert.equal(run.status, 0, run.stderr);
    assert.deepEqual(readdirSync(f.output).sort(), [
        "agenta--1.2.3.arm64_sequoia.bottle.json", "agenta-1.2.3.arm64_sequoia.bottle.tar.gz",
    ]);
    assert.equal(readFileSync(f.installedFormula, "utf8"), "previous");
    assert.equal(existsSync(f.keg), false);
    const main = f.operations().filter(([name]) => ["install", "linkage", "test", "bottle", "uninstall"].includes(name));
    assert.deepEqual(main.map(([name]) => name), [
        "install", "linkage", "test", "bottle", "uninstall", "install", "linkage", "test", "uninstall",
    ]);
    assert.ok(main[0].includes("--build-bottle"));
    assert.deepEqual(main[3], ["bottle", "--json", "--no-rebuild", "--root-url", rootURL, "tenfyzhong/tap/agenta"]);
    assert.ok(main[5].includes("--force-bottle"));
});

test("keeps an existing keg and restores formula on an isolated build failure", (t) => {
    const present = fixture(t, { installed: true });
    assert.notEqual(present.run().status, 0);
    assert.ok(existsSync(present.keg));
    assert.ok(present.operations().every(([name]) => name !== "uninstall"));
    assert.equal(readFileSync(present.installedFormula, "utf8"), "previous");

    const failed = fixture(t, { fail: "test" });
    assert.notEqual(failed.run().status, 0);
    assert.equal(existsSync(failed.keg), false);
    assert.equal(readFileSync(failed.installedFormula, "utf8"), "previous");
});

function buildMetadata(directory, nativeTag, bytes) {
    const local = "agenta--1.2.3." + nativeTag + ".bottle.tar.gz";
    const name = local.replace("agenta--", "agenta-");
    writeFileSync(join(directory, name), bytes);
    const raw = {
        "tenfyzhong/tap/agenta": {
            formula: { name: "agenta", pkg_version: "1.2.3" },
            bottle: {
                root_url: rootURL, rebuild: 0, cellar: "any_skip_relocation",
                tags: { [nativeTag]: {
                    filename: name, local_filename: local, sha256: createHash("sha256").update(bytes).digest("hex"),
                } },
            },
        },
    };
    writeFileSync(join(directory, local.replace(".tar.gz", ".json")), JSON.stringify(raw));
}

function runManifest(command, directory) {
    return spawnSync(process.execPath, [manifest, command, directory], {
        env: { ...process.env, RELEASE_TAG: "v1.2.3", BOTTLE_ROOT_URL: rootURL },
        encoding: "utf8",
    });
}

test("packs native metadata for three platform bottles and verifies release bytes on retry", (t) => {
    const directory = temp(t);
    for (const tag of nativeTags) buildMetadata(directory, tag, tag + " bottle");
    const pack = runManifest("pack", directory);
    assert.equal(pack.status, 0, pack.stderr);
    const published = JSON.parse(readFileSync(join(directory, "agenta-bottles.json"), "utf8"));
    assert.equal(published.length, 3);
    for (const filename of readdirSync(directory).filter(name => name.startsWith("agenta--"))) rmSync(join(directory, filename));
    const unpack = runManifest("unpack", directory);
    assert.equal(unpack.status, 0, unpack.stderr);
    assert.deepEqual(readdirSync(join(directory, "metadata")).sort(), nativeTags.map(tag => tag + ".bottle.json"));
    writeFileSync(join(directory, "agenta-1.2.3.arm64_sequoia.bottle.tar.gz"), "incorrect release bytes");
    assert.match(runManifest("unpack", directory).stderr, /Checksum mismatch.*arm64_sequoia/);
});

test("rejects missing platforms and metadata for a different release or archive", (t) => {
    const directory = temp(t);
    for (const tag of nativeTags.slice(1)) buildMetadata(directory, tag, tag);
    assert.match(runManifest("pack", directory).stderr, /Expected.*three|Missing.*arm64_linux/);
    buildMetadata(directory, "arm64_linux", "arm64 linux bottle");
    const metadata = join(directory, "agenta--1.2.3.arm64_linux.bottle.json");
    const original = readFileSync(metadata, "utf8");
    writeFileSync(metadata, original.replace(rootURL, "https://example.org"));
    assert.match(runManifest("pack", directory).stderr, /root URL/);
    writeFileSync(metadata, original.replace('"filename":"agenta-', '"filename":"../agenta-'));
    assert.match(runManifest("pack", directory).stderr, /filename/);
});
