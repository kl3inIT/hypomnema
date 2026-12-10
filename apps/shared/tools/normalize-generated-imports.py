#!/usr/bin/env python3
"""Drop `public` from generated Swift imports so Swift 6.2/6.3 does not warn on unused `public import`s.

swift-openapi-generator 1.14.4 emits `public import` in every split file behind a Swift >= 6.4
`@diagnose(UnusedImportAccess, as: ignored)` guard. On Swift 6.2/6.3 (Xcode 26.3), that guard is
inactive and unused `public import`s fail `.treatAllWarnings(as: .error)`. Without
`InternalImportsByDefault`, plain `import` remains public in Swift 6 and emits no warning.
"""

from pathlib import Path
import re
import sys

DIAGNOSE_GUARD = re.compile(
    r"^#if compiler\(>=6\.4\)\n@diagnose\(UnusedImportAccess, as: ignored\)\n#endif\n",
    re.MULTILINE,
)
PUBLIC_IMPORT = re.compile(
    r"^(@_spi\(Generated\) )?public import ",
    re.MULTILINE,
)


def main() -> int:
    if len(sys.argv) != 2:
        sys.stderr.write(f"usage: {sys.argv[0]} <generated-dir>\n")
        return 2
    gen_dir = Path(sys.argv[1])
    for path in sorted(gen_dir.glob("*.swift")):
        original = path.read_text(encoding="utf-8")
        updated = DIAGNOSE_GUARD.sub("", original)
        updated = PUBLIC_IMPORT.sub(r"\1import ", updated)
        if updated != original:
            path.write_text(updated, encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
