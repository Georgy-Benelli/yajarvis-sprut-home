"""Build both YaJarvis installation archives from the same manifest."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import zipfile

root = Path(__file__).resolve().parent

# Без аргументов — Linux ARM64 и ARMv7; `android-arm64` — отдельно, для Станций на Android (нужен ANDROID_NDK_HOME).
GOTARGETS = {"arm64": ("linux", "arm64"), "armv7": ("linux", "arm"), "android-arm64": ("android", "arm64")}
targets = sys.argv[1:] or ["arm64", "armv7"]


def go_env(arch):
    goos, goarch = GOTARGETS[arch]
    env = dict(os.environ, GOOS=goos, GOARCH=goarch, GOARM="7", CGO_ENABLED="0")
    if goos == "android":
        # С cgo имена в локальной сети разрешает Android: чистый Go ищет /etc/resolv.conf, которого там нет.
        ndk = Path(os.environ["ANDROID_NDK_HOME"])
        env.update(CGO_ENABLED="1", CC=str(next(ndk.glob("toolchains/llvm/prebuilt/*/bin/aarch64-linux-android23-clang"))))
    return env
manifest = json.loads((root / "plugin.json").read_text())
manifest["setup_guide"] = (root / "VOSK.md").read_text()
for arch in targets:
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        binary = Path(tmp) / manifest["main"]
        subprocess.run(["go", "build", "-trimpath", "-ldflags=-s -w", "-o", binary, "."],
                       check=True, env=go_env(arch), cwd=root)
        archive = Path(tmp) / f"jarvis-plugin-{arch}.zip"
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
            z.writestr("plugin.json", json.dumps(dict(manifest, arch=arch), ensure_ascii=False))
            z.write(binary, binary.name)
            z.write(root / "VOSK.md", "VOSK.md")
            z.write(root / "websocket-LICENSE.txt", "websocket-LICENSE.txt")
        archive.replace(root / archive.name)
