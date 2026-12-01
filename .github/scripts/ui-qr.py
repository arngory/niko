"""The caption of the QR dialog on the screen (ui/compose/NikoQrDialog): the texts nearest the node whose description
is the one given (the code's, "QR code"), under its closest ancestor that holds any; nothing when no such node shows.
Arguments: uiautomator's dump, the description (smoke.sh)."""
import sys
import xml.etree.ElementTree as ET

try:
    root = ET.parse(sys.argv[1]).getroot()
except (ET.ParseError, OSError):
    sys.exit(0)
parents = {child: parent for parent in root.iter() for child in parent}
code = next((n for n in root.iter("node") if n.get("content-desc") == sys.argv[2]), None)
node = code
while node is not None:
    texts = [n.get("text") for n in node.iter("node") if n.get("text")]
    if texts:
        print(" ".join(texts))
        break
    node = parents.get(node)
