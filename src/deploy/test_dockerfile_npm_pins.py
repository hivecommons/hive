"""Require Dockerfile npm installs to use reviewed dependency trees."""

import json
import os
import re
import sys
from pathlib import Path


# Also scan quoted shell bodies (RUN sh -c, exec-form RUN, and heredocs).
NPM = re.compile(
    r'''(?<![\w.-])["']?npm["']?[\s,"']+'''
    r'''((?:-[^\s,"';&|)\]]+[\s,"']+)*)'''
    r'''(install|i|in|ins|inst|insta|instal|add|ci|clean-install|ic|install-clean|isntall|isnt|isnta)'''
    r'''(?=[\s,"';&|)]|$)([^;&|)\n\]]*)'''
)
HELPER = "/usr/local/share/hive/image-npm-tool.cjs"

# Layer budget for a Dockerfile's final stage: every RUN/COPY/ADD is one image
# layer, the base image adds its own on top, and a Docker daemon with the
# classic image store refuses to load a chain deeper than 127 layers
# ("max depth exceeded" — hit by the arm64 freshness guard's local --load
# rebuild after #29423 pushed src/Dockerfile's runtime stage to 126 layers on
# a 4-layer base). 120 leaves single digits of room for base-image growth.
MAX_FINAL_STAGE_LAYERS = 120


def instructions(text):
    """Yield Dockerfile instructions with continuations and heredocs joined."""
    lines = iter(enumerate(text.splitlines(), 1))
    escape = "\\" if not re.search(r"(?m)^#\s*escape\s*=\s*`\s*$", text) else "`"
    for number, line in lines:
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        while line.endswith(escape):
            following = next(lines, None)
            if following is None:
                break
            part = following[1].strip()
            if not part or part.startswith("#"):
                continue
            line = line[:-1] + " " + part
        # A shell heredoc may itself contain a multiline npm command.
        for marker in re.findall(r'''(?:^|\s)<<-?["']?(\w+)["']?''', line):
            for _, part in lines:
                if part.strip() == marker:
                    break
                if not part.lstrip().startswith("#"):
                    line += "\n" + part
        yield number, line.replace("\\" + "\n", " ")


def read_lock(root, source):
    lock = json.loads((root / source / "package-lock.json").read_text())
    manifest = json.loads((root / source / "package.json").read_text())
    packages = lock["packages"]
    if manifest.get("dependencies") != packages[""].get("dependencies"):
        raise ValueError(f"{source} manifest and lock dependencies differ")
    for name, entry in packages.items():
        if name and not entry.get("inBundle") and not entry.get("integrity"):
            raise ValueError(f"{source} lockfile entry {name} has no integrity pin")
    return packages


def check_file(root, file):
    args, copies, checks = {}, {}, {}
    stage_layers = []
    last_number = 0
    for number, instruction in instructions(file.read_text()):
        kind, _, body = instruction.replace("\t", " ", 1).partition(" ")
        body = body.strip()
        last_number = number
        if kind.upper() == "FROM":
            args, copies, checks = {}, {}, {}
            stage_layers.append(0)
        if kind.upper() in {"RUN", "COPY", "ADD"} and stage_layers:
            # Only the final stage is ever loaded into a daemon; count its
            # layer-creating instructions for the budget check below.
            stage_layers[-1] += 1
        if kind.upper() == "ARG":
            name, sep, version = body.partition("=")
            if sep:
                args[name.strip()] = version.strip().strip("\"'")
        elif kind.upper() == "COPY":
            match = re.fullmatch(
                r"(src/(?:deploy/[\w.-]+|proxy))/package\.json \s*\1/package-lock\.json\s+(/\S+)/",
                body,
            )
            if match:
                source, prefix = match.groups()
                copies[prefix] = source
        elif kind.upper() == "RUN" or (
            kind.upper() == "ONBUILD" and body.upper().startswith("RUN ")
        ):
            # The check may lead the very RUN that installs (check first, then
            # npm ci) — src/Dockerfile keeps them in one layer to stay under
            # the daemon's 127-layer chain limit. The check still has to start
            # the RUN, and a folded check must be tied to its install with `&&`
            # so the RUN fails when the check does: a standalone check RUN
            # fullmatches, and a check followed by anything else (`|| echo`,
            # `; npm ci`) registers nothing, so a check whose failure only
            # warns can never stand in for the pin check (review note on
            # #29438: fullmatch or an anchored pattern, not a bare prefix).
            helper = re.fullmatch(
                rf"node {re.escape(HELPER)} check (\S+) (\w+)", body
            ) or re.match(rf"node {re.escape(HELPER)} check (\S+) (\w+)\s*&&", body)
            legacy = re.match(
                r"""node -e 'const lock=require\("([^"]+)/package-lock.json"\); const pinned=lock.packages\["node_modules/([^"]+)"\].version; if\(pinned!==process.env\.(\w+)\)""",
                body,
            )
            if helper:
                prefix, arg = helper.groups()
                checks[prefix] = (None, arg)
            if legacy:
                prefix, name, arg = legacy.groups()
                checks[prefix] = (name, arg)
            for install in NPM.finditer(body):
                try:
                    check_install(root, install, copies, checks, args)
                except (KeyError, OSError, ValueError) as error:
                    yield f"{file.relative_to(root)}:{number}: {error}"
    # A Docker daemon with the classic image store refuses to LOAD an image
    # whose layer chain exceeds 127 ("max depth exceeded"); the arm64
    # freshness guard in docker.yml rebuilds the PR image with --load, so an
    # oversized final stage fails CI there with no pointer to the cause. Base
    # images add a handful of layers on top (node:26-slim is 4), so keep the
    # final stage itself under this budget with room for base growth.
    if stage_layers and stage_layers[-1] > MAX_FINAL_STAGE_LAYERS:
        yield (
            f"{file.relative_to(root)}:{last_number}: final stage creates "
            f"{stage_layers[-1]} layers (RUN/COPY/ADD), over the "
            f"{MAX_FINAL_STAGE_LAYERS} budget: a daemon with the classic image "
            "store refuses to load an image whose layer chain exceeds 127 "
            "(max depth exceeded). Merge instructions or move setup into an "
            "earlier stage."
        )


def check_install(root, install, copies, checks, args):
    leading_options, verb, trailing_options = install.groups()
    options = leading_options + " " + trailing_options
    if verb not in {"ci", "clean-install", "ic", "install-clean"}:
        raise ValueError(f"npm {verb} resolves dependencies at build time; use npm ci with a committed lockfile")
    prefix = re.search(r'''--prefix[=\s,"']+(/[^\s,"']+)''', options)
    if not prefix or prefix[1] not in copies:
        raise ValueError("npm ci requires an explicit --prefix with an earlier COPY of the committed manifest and lockfile")
    if not re.search(r'''(?:^|[\s,"'])--ignore-scripts(?=[\s,"']|$)''', options):
        raise ValueError("npm ci requires --ignore-scripts")
    if re.search(r'''(?:^|[\s,"'])(?:--global|-g|--no-ignore-scripts|--ignore-scripts=false)(?=[\s,"']|$)''', options):
        raise ValueError("npm ci must use its copied lockfile and keep lifecycle scripts disabled")
    source = copies[prefix[1]]
    packages = read_lock(root, source)
    # The proxy is an application with several dependencies and no CLI ARG.
    if source == "src/proxy":
        return
    if prefix[1] not in checks:
        raise ValueError(f"npm ci for {source} requires a lockfile version check against its Docker ARG")
    name, arg = checks[prefix[1]]
    if name is None:
        dependencies = packages[""]["dependencies"]
        if len(dependencies) != 1:
            raise ValueError(f"{source} must declare exactly one tool")
        name = next(iter(dependencies))
    version = packages[f"node_modules/{name}"]["version"]
    if args.get(arg) != version:
        raise ValueError(f"{source} pins {name}@{version}, but {arg}={args.get(arg)}")


def main(root):
    files = []
    for directory, dirs, names in os.walk(root):
        dirs[:] = [name for name in dirs if name not in {".git", "node_modules", "vendor", "testdata"}]
        for name in names:
            if name == "Dockerfile" or name.startswith("Dockerfile.") or name.endswith(".Dockerfile"):
                files.append(Path(directory) / name)
    if len(files) < 8:
        sys.exit(f"Found only {len(files)} Dockerfiles under {root}; check the sweep root")
    errors = [error for file in sorted(files) for error in check_file(root, file)]
    if errors:
        sys.exit("\n".join(errors))
    print(f"Checked npm install instructions in {len(files)} Dockerfiles")


if __name__ == "__main__":
    main(Path(sys.argv[1]).resolve())
