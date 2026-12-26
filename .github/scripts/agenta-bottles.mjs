import { createHash } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdir, readFile, readdir, writeFile } from "node:fs/promises";
import { join } from "node:path";

const qualified = "tenfyzhong/tap/agenta";
const platforms = ["arm64_linux", "arm64_sequoia", "x86_64_linux"];
const metadataAsset = "agenta-bottles.json";

function verifyMetadata(raw, version, rootURL, platform) {
    const { formula, bottle } = raw[qualified] ?? {};
    if (Object.keys(raw).length !== 1 || formula?.name !== "agenta" || formula.pkg_version !== version) {
        throw new Error("Unexpected formula or bottle version");
    }
    if (bottle?.root_url !== rootURL || bottle.rebuild !== 0) {
        throw new Error("Unexpected bottle root URL or rebuild number");
    }
    const spec = bottle.tags?.[platform];
    const suffix = version + "." + platform + ".bottle.tar.gz";
    if (Object.keys(bottle.tags ?? {}).length !== 1 ||
        spec?.filename !== "agenta-" + suffix ||
        spec.local_filename !== "agenta--" + suffix) {
        throw new Error("Unexpected bottle filename for " + platform);
    }
    if (!/^[a-f0-9]{64}$/.test(spec.sha256)) throw new Error("Invalid SHA256 for " + platform);
    return spec;
}

async function verifyArchive(directory, spec) {
    const digest = createHash("sha256");
    for await (const chunk of createReadStream(join(directory, spec.filename))) digest.update(chunk);
    if (digest.digest("hex") !== spec.sha256) throw new Error("Checksum mismatch: " + spec.filename);
}

async function metadataFiles(directory, version) {
    const entries = await readdir(directory);
    const names = entries.filter(file => file.endsWith(".bottle.json"));
    if (names.length !== platforms.length) throw new Error("Expected metadata for all three native bottle platforms");
    return Promise.all(platforms.map(async platform =>
        JSON.parse(await readFile(join(directory, "agenta--" + version + "." + platform + ".bottle.json"), "utf8"))
    ));
}

async function main() {
    const [command, directory] = process.argv.slice(2);
    if (!["pack", "unpack"].includes(command) || !directory) {
        throw new Error("Usage: node agenta-bottles.mjs pack|unpack <directory>");
    }
    const tag = process.env.RELEASE_TAG;
    const rootURL = process.env.BOTTLE_ROOT_URL;
    if (!/^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(tag) || !rootURL) {
        throw new Error("Set RELEASE_TAG to a stable tag and BOTTLE_ROOT_URL to its download root");
    }
    const version = tag.replace(/^v/, "");
    const metadataPath = join(directory, metadataAsset);
    const records = command === "pack" ? await metadataFiles(directory, version) :
        JSON.parse(await readFile(metadataPath, "utf8"));
    if (!Array.isArray(records) || records.length !== platforms.length) {
        throw new Error("Expected metadata for all three native bottle platforms");
    }
    for (const [index, platform] of platforms.entries()) {
        const spec = verifyMetadata(records[index], version, rootURL, platform);
        await verifyArchive(directory, spec);
    }
    if (command === "pack") {
        await writeFile(metadataPath, JSON.stringify(records) + "\n");
        return;
    }
    const dest = join(directory, "metadata");
    await mkdir(dest, { recursive: true });
    for (const [index, platform] of platforms.entries()) {
        await writeFile(join(dest, platform + ".bottle.json"), JSON.stringify(records[index]));
    }
}

main().catch(error => {
    console.error(error.message);
    process.exitCode = 1;
});
