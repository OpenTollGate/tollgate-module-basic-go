#!/usr/bin/env python3
"""Contract: the ngit release shards are regenerated AND their manifest
lookups resolve against the real packaging/build-inputs.json.

Why this exists (2026-12-27): the generator's own ``--check`` — run by the
release-guard job and now by the pre-commit hook — only proves the committed
shards equal the template. It cannot see a template reading keys the manifest
no longer has. The apk shards' "Resolve the pinned SDK image reference" step
read ``.openwrt_sdk.release`` and ``.openwrt_sdk.targets[$sdk]`` after the
manifest had split into ``.openwrt_sdk.releases[<era>]``: DIGEST resolved
empty and every SDK shard died before building, with --check green the whole
time (and the eight ipk shards were stale for another reason — a dependency
added to the template but never rendered — which --check does see, but only
where it runs).

Checks (exit 1 on any failure):
  1. regeneration — ``scripts/ngit-gen-shards.py --check`` passes;
  2. manifest lookups — every jq expression a rendered shard evaluates
     against ``"$INPUTS"`` is evaluated here against the real manifest with
     the ``--arg`` bindings the step takes from its matrix, for every leg of
     that shard; ``null`` or empty is a failure (the manifest has no such
     key for that leg), and so is a jq that reads ``"$INPUTS"`` in a shape
     this check does not parse — it is reported, never skipped;
  3. resolver agreement — the ``openwrt/sdk:<target>-<release>@<digest>``
     reference a shard composes for a leg equals what
     ``packaging/build-env.sh sdk_image_ref`` returns for the same target
     and era, so the shard and the local SDK lane can never name different
     images.

Usage: python3 tests/contract/check-ngit-shards.py   (repo root; needs jq)
"""
from __future__ import annotations

import json
import re
import subprocess
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent.parent
GENERATOR = REPO / "scripts" / "ngit-gen-shards.py"
PLAN = REPO / "packaging" / "ngit-release-matrix.json"
MANIFEST = REPO / "packaging" / "build-inputs.json"
OUTDIR = REPO / ".ngit" / "act" / "workflows"

# A manifest lookup in a rendered shard:
#   DIGEST=$(jq -r --arg f "$FMT" --arg sdk "$SDK" \
#             '.openwrt_sdk.releases[$f]...' "$INPUTS")
# The expression is single-quoted and immediately followed by "$INPUTS"; a
# backslash-newline may sit after -r, between the --arg list and the
# expression, anywhere the shell allows a continuation.
LOOKUP = re.compile(
    r"(?P<var>\w+)=\$\(\s*jq\s+-r\s+(?:\\\s*)*(?P<args>(?:--arg\s+\w+\s+\"\$\w+\"\s*(?:\\\s*)*)*)"
    r"'(?P<expr>[^']+)'\s+\"\$INPUTS\"",
    re.DOTALL,
)
ARG = re.compile(r"--arg\s+(\w+)\s+\"\$(\w+)\"")
INPUTS_READ = re.compile(r"\"\$INPUTS\"")


def raw_lookups(text: str) -> list[tuple[int, str]]:
    """Every `"$INPUTS"` a jq command reads, whatever the quoting of its
    expression: the read's command is its line plus the lines it continues
    (a backslash-newline may sit between --arg and the expression)."""
    lines = text.splitlines(keepends=True)
    out: list[tuple[int, str]] = []
    pos = 0
    for i, line in enumerate(lines):
        for m in INPUTS_READ.finditer(line):
            window = line
            j = i
            while j > 0 and lines[j - 1].rstrip("\r\n").endswith("\\"):
                j -= 1
                window = lines[j] + window
            if re.search(r"\bjq\b", window):
                out.append((pos + m.start(), line.strip()))
        pos += len(line)
    return out
# Shell variables a step binds from the matrix, by the matrix field they carry.
MATRIX_BINDING = {"SDK": "sdk", "FMT": "format"}
# The reference the apk step composes from its two lookups.
SDK_REF = re.compile(r'resolved SDK_REF=([^\s"]+)')

failures: list[str] = []
notes: list[str] = []


def fail(msg: str) -> None:
    failures.append(msg)


def jq(args: dict[str, str], expr: str) -> str:
    cmd = ["jq", "-r"]
    for k, v in args.items():
        cmd += ["--arg", k, v]
    cmd.append(expr)
    cmd.append(str(MANIFEST))
    proc = subprocess.run(cmd, capture_output=True, text=True)
    return proc.stdout.strip() if proc.returncode == 0 else f"<jq error: {proc.stderr.strip()}>"


def sdk_image_ref(target: str, era: str) -> str:
    """The repo's own resolver, asked the same question."""
    script = '. "$1/packaging/build-env.sh"; sdk_image_ref "$2" "$3"'
    proc = subprocess.run(
        ["bash", "-c", script, "_", str(REPO), target, era],
        capture_output=True, text=True,
        env={"PATH": "/usr/bin:/bin", "TG_ROOT": str(REPO), "TG_PACKAGE_FORMAT": era, "SOURCE_DATE_EPOCH": "0"},
    )
    return proc.stdout.strip()


def check_regeneration() -> bool:
    proc = subprocess.run([sys.executable, str(GENERATOR), "--check"], capture_output=True, text=True, cwd=REPO)
    if proc.returncode != 0:
        out = (proc.stderr + proc.stdout).strip()
        fail("the committed shards do not match scripts/ngit-gen-shards.py — regenerate:\n" + out)
        return False
    notes.append("shards regenerate byte-identical from packaging/ngit-release-matrix.json")
    return True


def check_lookups() -> int:
    plan = json.loads(PLAN.read_text())
    lookups = 0
    for shard in plan["shards"]:
        path = OUTDIR / f"build-package-{shard['id']}.yml"
        if not path.is_file():
            fail(f"{path.name}: missing (the plan declares the shard)")
            continue
        text = path.read_text()
        found = list(LOOKUP.finditer(text))
        # Every jq that reads the manifest through "$INPUTS" must be one of the
        # parsed lookups. A lookup in a shape LOOKUP does not know — other
        # quoting, another flag order — is reported, never skipped: until
        # 2026-12-27 the old key in double quotes was passed over silently
        # and the shard read as healthy (review).
        for start, shape in raw_lookups(text):
            if not any(l.start() <= start and start + len('"$INPUTS"') <= l.end() for l in found):
                line = text.count("\n", 0, start) + 1
                fail(
                    f"{path.name}:{line}: reads the manifest with jq in a shape this check does not "
                    f"parse ({shape[:90]}) — teach LOOKUP; an unparsed lookup is exactly the "
                    f"drift this fence exists to see"
                )
        if not found:
            continue
        for leg in shard["legs"]:
            bound: dict[str, str] = {}
            resolved: dict[str, str] = {}
            for m in found:
                bound = {}
                for name, shellvar in ARG.findall(m.group("args")):
                    if shellvar not in MATRIX_BINDING:
                        fail(f"{path.name}: lookup binds --arg {name} from ${shellvar}, which this check cannot read from the matrix — teach MATRIX_BINDING")
                        break
                    field = MATRIX_BINDING[shellvar]
                    if field not in leg:
                        break
                    bound[name] = str(leg[field])
                if not bound:
                    continue  # a leg without the binding's matrix field never runs this step
                value = jq(bound, m.group("expr"))
                lookups += 1
                if value in ("", "null") or value.startswith("<jq error"):
                    fail(
                        f"{path.name}: '{m.group('expr')}' resolves to '{value or '<empty>'}' for "
                        f"{', '.join(f'{k}={v}' for k, v in bound.items())} — the manifest has no such key "
                        f"(packaging/build-inputs.json)"
                    )
                resolved[m.group("var")] = value
            # Resolver agreement, where the shard composes an image reference.
            ref_m = SDK_REF.search(text)
            if ref_m and "sdk" in leg and {"RELEASE", "DIGEST"} <= resolved.keys():
                composed = ref_m.group(1)
                for name, value in {**resolved, "SDK": str(leg["sdk"])}.items():
                    composed = composed.replace("${" + name + "}", value)
                if "$" in composed:
                    fail(f"{path.name}: SDK reference '{composed}' still carries an unresolved variable")
                    continue
                expected = sdk_image_ref(str(leg["sdk"]), str(leg["format"]))
                if composed != expected:
                    fail(
                        f"{path.name}: composes {composed} for {leg['sdk']}/{leg['format']}, but "
                        f"packaging/build-env.sh sdk_image_ref resolves {expected} — the shard and the "
                        f"local SDK lane would build from different images"
                    )
    if lookups:
        notes.append(f"{lookups} manifest lookup(s) across the rendered shards resolve against the real manifest")
    return lookups


def main() -> int:
    if not check_regeneration():
        # Stale shards cannot be evaluated meaningfully; regenerate first.
        pass
    lookups = check_lookups()
    if lookups == 0:
        fail("no manifest lookup found in any rendered shard — the generator's templates changed; this check must follow")
    for n in notes:
        print(f"  {n}")
    if failures:
        print("\n❌ NGIT SHARD DRIFT:")
        for f in failures:
            print(f"  🔴 {f}")
        print(
            "\nFix: scripts/ngit-gen-shards.py (regenerate), and make the template read the keys\n"
            "packaging/build-inputs.json actually carries (.openwrt_sdk.releases[<era>]…)."
        )
        return 1
    print("✅ ngit shards are regenerated and their manifest lookups resolve.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
