"""Build both YaJarvis installation archives from the same manifest."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import zipfile

root = Path(__file__).resolve().parent
manifest = json.loads((root / "plugin.json").read_text())
manifest["setup_guide"] = (root / "VOSK.md").read_text()
for arch, goarch in (("arm64", "arm64"), ("armv7", "arm")):
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        binary = Path(tmp) / manifest["main"]
        env = dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0")
        if goarch == "arm":
            env["GOARM"] = "7"
        subprocess.run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", binary, "."],
                       check=True, env=env, cwd=root)
        archive = Path(tmp) / f"jarvis-plugin-{arch}.zip"
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
            z.writestr("plugin.json", json.dumps(dict(manifest, arch=arch), ensure_ascii=False))
            z.write(binary, binary.name)
            z.write(root / "VOSK.md", "VOSK.md")
            z.write(root / "websocket-LICENSE.txt", "websocket-LICENSE.txt")
        archive.replace(root / archive.name)
