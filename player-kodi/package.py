"""Build the installable ZIP from an explicit list of runtime files."""
from pathlib import Path
from xml.etree import ElementTree
from zipfile import ZIP_DEFLATED, ZipFile

source = Path(__file__).parent / "plugin.video.player"
version = ElementTree.parse(source / "addon.xml").getroot().attrib["version"]
target = source.with_name(f"{source.name}-{version}.zip")
with ZipFile(target, "w", ZIP_DEFLATED) as archive:
    for name in ("addon.xml", "addon.py", "player.py"):
        archive.write(source / name, f"{source.name}/{name}")
print(target)
