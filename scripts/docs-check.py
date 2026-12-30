"""Offline checks for Conch's Markdown documentation (issue #2758)."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from functools import cache
from html import unescape
import json
import os
from pathlib import Path
import re
import subprocess
import unicodedata
from urllib.parse import unquote, urlsplit


VERSION = r"\d+\.\d+\.\d+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?"
RELEASE_HEADING = re.compile(rf"^## \[v?({VERSION})\]", re.M)
TAG = rf"(?<![\w.-])v({VERSION})(?![\w-]|\.\w)"
# alpha.N, or alpha.N.M for a hotfix.
SHORT_ALPHA = r"(?<![\w.-])(alpha\.\d+(?:\.\d+)?)(?![\w-]|\.\w)"
FRESH = (
    r"\b(?:(?:latest|current|newest|currently released)\s+"
    r"(?:(?:Conch(?:'s)?|published|available|stable|released|alpha)\s+){0,3}"
    r"(?:pre[- ]?release|release|version|tag|alpha|build)(?:\s+(?:version|tag))?\b"
    r"|(?:latest|current|newest)(?=\s*(?:is\b|[:=])))"
)
BRIDGE = r"""(?:[\s:*=_,|()'"`“”‘’–—-]|\b(?:of|Conch|is|was|the|now|as|at|on)\b)*"""
CLAIMS = (
    re.compile(FRESH + BRIDGE + TAG, re.I),
    re.compile(TAG + BRIDGE + FRESH, re.I),
)
# The root README also makes current release claims as "Available in
# alpha.31" or "the alpha.31 release notes", with a short alpha version or a
# full tag. It must make at least one for the newest CHANGELOG release.
README_VERSION = rf"(?:{SHORT_ALPHA}|{TAG})"
README_SHORT_CLAIMS = (
    re.compile(rf"(?:{FRESH}|\b(?:latest|current|newest|available\s+in)\b){BRIDGE}{README_VERSION}", re.I),
    re.compile(rf"{README_VERSION}{BRIDGE}(?:{FRESH}|\brelease\s+notes\b)", re.I),
)
EXCLUDED = ("docs/adr/", "docs/design/mockups/", "docs/reviews/")
NON_COMPONENTS = ("third_party/", "scripts/testdata/")
HISTORICAL = "<!-- docs-check: historical -->"
END_HISTORICAL = "<!-- docs-check: end-historical -->"
MATRIX = "<!-- platforms-matrix -->"

FENCE = re.compile(r"^ {0,3}(`{3,}|~{3,})(.*)$")
CODE = r"(?<!`)(`+)(?!`)(?:(?!\n[ \t]*\n).)+?(?<!`)\1(?!`)"
CODE_SPAN = re.compile(CODE, re.S)
CODE_OR_COMMENT = re.compile(CODE + r"|<!--.*?-->", re.S)
CODE_OR_EMPHASIS = re.compile(CODE + r"|(?<!\w)(_+)([^_]+?)\2(?!\w)", re.S)

# Common GFM inline and reference links, including angle destinations, titles,
# escaped characters, and balanced parentheses in destinations.
LABEL = r"(?:\\.|[^\[\]\\\n]|\[[^\[\]\n]*\])+"
DESTINATION = r"""<[^<>\n]+>|(?:\\.|[^\s()\\]|\((?:\\.|[^\s()\\]|\([^\s()]*\))*\))+"""
TITLE = r"""(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?"""
REFERENCE = re.compile(
    rf"^ {{0,3}}\[({LABEL})\]:[ \t]*(?:\n[ \t]*)?({DESTINATION}){TITLE}[ \t]*$",
    re.M,
)
LINK = re.compile(
    rf"""(?<!\\)!?\[(?P<label>{LABEL})\](?:
        \(\s*(?P<destination>{DESTINATION}){TITLE}\s*\)
        |\[(?P<reference>[^\[\]\n]*)\]
    )? | <(?P<autolink>https?://[^<>\s]+)>
    | (?<![\w"'=])(?P<bare>https?://[^\s<>"'`]+)""",
    re.X | re.I,
)
ATX = re.compile(r"^ {0,3}#{1,6}(?:[ \t]+|$)(.*)$")
SETEXT = re.compile(r"^ {0,3}(?:=+|-+)[ \t]*$")
NAMED_ANCHOR = re.compile(r"""<a\b[^>]*\s(?:id|name)\s*=\s*["']([^"']+)["']""", re.I)
SOURCE_LINES = re.compile(r"L[1-9][0-9]*(?:-L[1-9][0-9]*)?")
STATUSES = ("released", "technical-preview", "validation", "planned")
STATUS_WORD = re.compile(
    r"^(released|technical[ -]+preview|validation|planned)(?=$|[\s.,;:(!—–*_`])",
    re.I,
)
INSTALL_STATUS = re.compile(r"^[ \t]*[*_]*Status:[*_ \t]*(.*)$", re.I | re.M)
RELEASE_PATH = re.compile(r"^releases/(latest(?:/|$)|(?:download|tag)/([^/]+))")


def semver(version):
    core, sep, prerelease = version.partition("-")
    identifiers = tuple(
        (0, int(part)) if part.isdigit() else (1, part)
        for part in prerelease.split(".")
    )
    return tuple(map(int, core.split("."))), not sep, identifiers


def blank(text):
    """Mask syntax without changing offsets or line breaks."""
    return re.sub(r"[^\n]", " ", text)


def markdown(path, report=None):
    """Return visible Markdown and the line numbers marked as historical."""
    lines = []
    fence = None
    for line in path.read_text(encoding="utf-8").splitlines(keepends=True):
        match = FENCE.match(line)
        if fence:
            lines.append(blank(line))
            if match and match[1].startswith(fence) and not match[2].strip():
                fence = None
        elif match:
            fence = match[1]
            lines.append(blank(line))
        else:
            lines.append(line)

    source = "".join(lines)
    historical = set()
    start = None

    def comment(match):
        nonlocal start
        if match[1]:
            return match[0]
        if match[0] == MATRIX:
            return match[0]
        if match[0] not in (HISTORICAL, END_HISTORICAL):
            return blank(match[0])
        line = source.count("\n", 0, match.start()) + 1
        before, _, after = lines[line - 1].partition(match[0])
        standalone = not (before.strip() or after.strip())
        if match[0] == HISTORICAL:
            if not standalone:
                historical.add(line)
            elif start is None:
                start = line
            elif report:
                report(line, "nested historical block")
        elif standalone and start is not None:
            historical.update(range(start, line + 1))
            start = None
        elif report:
            report(line, "unexpected end-historical marker")
        return blank(match[0])

    visible = CODE_OR_COMMENT.sub(comment, source)
    if start is not None and report:
        report(start, "historical block has no end-historical marker")
    return visible, historical


def reference_key(label):
    return " ".join(label.split()).casefold()


def links(source):
    references = {}
    for match in REFERENCE.finditer(source):
        references.setdefault(reference_key(match[1]), match[2])
    source = REFERENCE.sub(lambda m: blank(m[0]), source)
    masked = CODE_SPAN.sub(lambda m: blank(m[0]), source)
    for match in LINK.finditer(masked):
        destination = match["destination"] or match["autolink"]
        if match["bare"]:
            destination = match["bare"].rstrip(".,;:!?]")
            while destination.endswith(")") and destination.count(")") > destination.count("("):
                destination = destination[:-1]
        elif match["label"] and destination is None:
            label = source[match.start("label"):match.end("label")]
            destination = references.get(reference_key(match["reference"] or label))
        if destination:
            yield match, unescape(re.sub(r"\\([^\w\s])", r"\1", destination.strip("<>")))


@cache
def anchors(path):
    visible, _ = markdown(path)
    without_code = CODE_SPAN.sub(lambda m: blank(m[0]), visible)
    result = set(NAMED_ANCHOR.findall(without_code))
    used = set()
    previous = ""
    for line in visible.splitlines():
        line = re.sub(r"^(?: {0,3}>[ \t]?)+", "", line)
        heading = ATX.match(line)
        if heading:
            name = re.sub(r"[ \t]+#+[ \t]*$", "", heading[1])
        elif previous and SETEXT.fullmatch(line):
            name = previous
        else:
            previous = line.strip() if line[:1].isalnum() or line.startswith(("`", "*", "[")) else ""
            continue
        previous = ""
        name = LINK.sub(lambda m: m["label"] or m["autolink"] or m["bare"], name)
        name = unescape(re.sub(r"<[^>]*>", "", name)).strip().lower()
        # Keep inner underscores, including in code spans and identifiers.
        name = CODE_OR_EMPHASIS.sub(lambda m: m[0] if m[1] else m[3], name)
        slug = "".join(
            "-" if char == " " else char
            for char in name
            if char in " -_" or unicodedata.category(char)[0] in "LMN"
        )
        unique, suffix = slug, 0
        while unique in used:
            suffix += 1
            unique = f"{slug}-{suffix}"
        used.add(unique)
    return result | used


def check_link(root, source, destination, newest, historical, report):
    try:
        url = urlsplit(destination)
    except ValueError:
        report(f"malformed link {destination!r}")
        return
    path = unquote(url.path)
    release_path = path.lstrip("/")
    if url.netloc.lower() == "github.com" and release_path.lower().startswith("njdaniel/conch/"):
        release_path = release_path[len("njdaniel/conch/"):]
    elif url.scheme or url.netloc:
        release_path = ""
    release = RELEASE_PATH.match(release_path)
    if release:
        if release[2] is None:
            report(f"stable-only /releases/latest link {destination!r}; use the releases page")
        elif not historical and release[2] != f"v{newest}":
            report(f"stale release link {destination!r}; expected v{newest} or the releases page")
        return

    if url.scheme or url.netloc or path.startswith("/"):
        return
    target = (source.parent / path).resolve() if path else source
    if not target.is_relative_to(root) or not target.exists():
        report(f"broken relative link {destination!r}")
        return
    if not url.fragment:
        return
    fragment = unquote(url.fragment)
    if target.is_file() and SOURCE_LINES.fullmatch(fragment):
        return
    if target.is_dir():
        target = (target / "README.md").resolve()
    if target.suffix.lower() == ".md" and (
        not target.is_relative_to(root) or not target.is_file() or fragment not in anchors(target)
    ):
        report(f"broken anchor #{fragment} in {destination!r}")


def status_word(text):
    match = STATUS_WORD.match(text.strip(" *_`"))
    return re.sub(r"[ -]+", "-", match[1].lower()) if match else None


def check_platforms(root, readme, report):
    config = "docs/platforms.json"
    try:
        platforms = json.loads((root / config).read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        report(config, 1, str(exc))
        return
    if not isinstance(platforms, dict) or not platforms:
        report(config, 1, "expected a nonempty object keyed by platform")
        return
    for name, entry in platforms.items():
        if not isinstance(entry, dict) or entry.get("status") not in STATUSES or "install_doc" not in entry:
            report(config, 1, f"{name} needs a valid status and install_doc")
            continue
        path = entry["install_doc"]
        if path is None:
            continue
        if not isinstance(path, str):
            report(config, 1, f"{name} install_doc must be a Markdown path or null")
            continue
        target = (root / path).resolve()
        if not target.is_relative_to(root / "docs") or target.suffix != ".md" or not target.is_file():
            report(config, 1, f"{name} install_doc does not name an existing docs Markdown file: {path!r}")
            continue
        visible, _ = markdown(target)
        lines = list(INSTALL_STATUS.finditer(visible))
        if len(lines) != 1:
            report(path, 1, f"{name} needs one Status: {entry['status']} declaration")
        elif status_word(lines[0][1]) != entry["status"]:
            line = visible.count("\n", 0, lines[0].start()) + 1
            report(path, line, f"{name} platform status mismatch; expected {entry['status']}")

    matrix_lines = {
        number for number, line in enumerate(
            CODE_SPAN.sub(lambda m: blank(m[0]), readme).splitlines(), 1
        )
        if MATRIX in line and (line.strip() == MATRIX or line.lstrip().startswith("|"))
    }
    if not matrix_lines:
        report("README.md", 1, f"no {MATRIX} marker on the platform table")
        return
    expected = {name.casefold(): entry for name, entry in platforms.items() if isinstance(entry, dict)}
    seen = set()
    lines = readme.splitlines()
    # Mark the contiguous table containing a row marker, or the one
    # immediately following a standalone marker.
    rows = set()
    for number in matrix_lines:
        first = last = number
        if lines[number - 1].strip() == MATRIX:
            while last < len(lines) and not lines[last].strip():
                last += 1
            first = last + 1
        else:
            while first > 1 and lines[first - 2].lstrip().startswith("|"):
                first -= 1
        while last < len(lines) and lines[last].lstrip().startswith("|"):
            last += 1
        rows.update(range(first, last + 1))
    for number in sorted(rows):
        line = lines[number - 1]
        row = line.replace(MATRIX, "").strip()
        cells = row.strip("|").split("|")
        name = cells[0].strip(" *_`")
        if name.casefold() == "platform" or re.fullmatch(r":?-+:?", name):
            continue
        key = name.casefold()
        if key not in expected or key in seen:
            report("README.md", number, f"unknown or duplicate platform row {name!r}")
            continue
        seen.add(key)
        want = expected[key].get("status")
        if len(cells) < 2 or not want or status_word(cells[1]) != want:
            report("README.md", number, f"{name} platform status mismatch; expected {want}")
    for name in sorted(expected.keys() - seen):
        report("README.md", 1, f"missing README platform row for {name}")


def check_external(url):
    result = subprocess.run(
        ["curl", "--disable", "--head", "--fail", "--location",
         "--connect-timeout", "3", "--max-time", "5", "--max-redirs", "5",
         "--proto", "=http,https", "--proto-redir", "=http,https",
         "--silent", "--show-error", "--output", "/dev/null", "--", url],
        capture_output=True, text=True, check=False,
    )
    if result.returncode:
        return result.stderr.strip() or f"curl exit {result.returncode}"
    return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--external", action="store_true", help="also report external HEAD failures (advisory)")
    options = parser.parse_args()
    root = Path(os.environ.get("DOCS_CHECK_ROOT", Path(__file__).resolve().parent.parent)).resolve()
    changelog = Path(os.environ.get("DOCS_CHECK_CHANGELOG", root / "CHANGELOG.md"))
    release = RELEASE_HEADING.search(changelog.read_text(encoding="utf-8"))
    if not release:
        raise ValueError("CHANGELOG.md has no release heading")
    newest = release[1]
    newest_version = semver(newest)
    newest_core = newest.partition("-")[0]
    files = subprocess.run(
        ["git", "ls-files", "-z", "--cached", "--", "*.md"],
        cwd=root, capture_output=True, text=True, check=True,
    ).stdout.split("\0")
    urls = {}
    failed = False

    def report(path, line, problem):
        nonlocal failed
        failed = True
        print(f"docs-check: {path}:{line}: {problem}", flush=True)

    readme = ""
    readme_current = False
    for path in sorted(set(files) - {""}):
        if path.startswith(EXCLUDED) or not (
            path.startswith("docs/") or
            (Path(path).name == "README.md" and not path.startswith(NON_COMPONENTS))
        ):
            continue
        source = root / path
        # A tracked file can be removed in the working tree before it is staged.
        if not source.is_file() or not source.resolve().is_relative_to(root):
            continue
        visible, historical = markdown(source, lambda line, problem: report(path, line, problem))
        if path == "README.md":
            readme = visible
        prose = list(REFERENCE.sub(lambda m: blank(m[0]), visible))
        for match, destination in links(visible):
            line = visible.count("\n", 0, match.start()) + 1
            check_link(root, source, destination, newest, line in historical,
                       lambda problem: report(path, line, problem))
            if options.external and destination.lower().startswith(("http://", "https://")):
                urls.setdefault(destination.split("#", 1)[0], f"{path}:{line}")
            # Preserve link labels for version claims, masking their URLs.
            start_label, end_label = match.span("label") if match["label"] else (match.start(), match.start())
            prose[match.start():start_label] = blank(visible[match.start():start_label])
            prose[end_label:match.end()] = blank(visible[end_label:match.end()])
        # A marked line is a boundary for wrapped release claims.
        plain = "".join(
            blank(line) if number in historical else line
            for number, line in enumerate("".join(prose).splitlines(keepends=True), 1)
        )
        plain = re.sub(r"[*`]", " ", plain)
        patterns = CLAIMS + README_SHORT_CLAIMS if path == "README.md" else CLAIMS
        reported = set()
        for paragraph in re.finditer(r"(?m)^[ \t]*\S[^\n]*(?:\n[ \t]*\S[^\n]*)*", plain):
            for pattern in patterns:
                for claim in pattern.finditer(paragraph[0]):
                    group = next(i for i in range(1, len(claim.groups()) + 1) if claim[i])
                    version = claim[group]
                    if version.lower().startswith("alpha."):
                        tag = version
                        version = f"{newest_core}-{version.lower()}"
                    else:
                        tag = f"v{version}"
                    line = plain.count("\n", 0, paragraph.start() + claim.start(group)) + 1
                    if path == "README.md" and semver(version) == newest_version:
                        readme_current = True
                    if semver(version) < newest_version and (line, version) not in reported:
                        report(path, line, f"stale latest/current claim {tag}; CHANGELOG.md names v{newest}")
                        reported.add((line, version))
    if (root / "README.md").is_file() and "README.md" in files and not readme_current:
        report("README.md", 1, f"no current release claim for v{newest} (CHANGELOG.md's newest); "
               f"update the \"Available in\" heading")
    check_platforms(root, readme, report)

    if options.external:
        try:
            with ThreadPoolExecutor(max_workers=8) as workers:
                for (url, location), error in zip(urls.items(), workers.map(check_external, urls)):
                    if error:
                        print(f"docs-check: external (advisory): {location}: {url}: {error}")
        except FileNotFoundError:
            print("docs-check: external (advisory): curl is unavailable")
    if not failed:
        print(f"docs-check: OK (CHANGELOG release v{newest})")
    return int(failed)


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        raise SystemExit(f"docs-check: {exc}") from None
