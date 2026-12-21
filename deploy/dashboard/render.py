"""Patch a private staging copy. Never load live dashboard files as root."""
import argparse
import re
import sys
from pathlib import Path
from textwrap import indent

import yaml

HERE = Path(__file__).resolve().parent
ICONS = {"aurora": "aurora", "aurorapro": "aurora", "seerr": "seerr",
         "newestrequests": "seerr", "lumi": "lumi", "store": "store",
         "tinyauth": "tinyauth", "tinyauthlogin": "tinyauth"}
ICON = "/icons/aurorapro/{}.svg"
ENDPOINT = "https://{{HOMEPAGE_VAR_DOMAIN}}/api/service/dashboard"
WIDGETS = """- type: customapi
  url: https://{{HOMEPAGE_VAR_DOMAIN}}/api/service/dashboard
  headers:
    Authorization: "Bearer {{HOMEPAGE_VAR_AURORA_DASHBOARD_KEY}}"
  refreshInterval: 15000
  mappings:
    - field: movies
      label: Movies
    - field: shows
      label: Shows
    - field: active_streams
      label: Streams
- type: customapi
  url: https://{{HOMEPAGE_VAR_DOMAIN}}/api/service/dashboard
  headers:
    Authorization: "Bearer {{HOMEPAGE_VAR_AURORA_DASHBOARD_KEY}}"
  refreshInterval: 15000
  display: dynamic-list
  mappings:
    items: streams
    name: title
    label: remaining
"""
BEGIN = "/* aurorapro:store-link begin */"
END = "/* aurorapro:store-link end */"


def require(ok, message):
    if not ok:
        raise ValueError(message)


def stream_placeholder_safe(data):
    # Homepage can hide a failed widget entirely. Only customize cards
    # where no other list could occupy the stream widget's position.
    expected = shape(yaml.compose(WIDGETS, Loader=yaml.SafeLoader))
    for _, name, card in cards(yaml.compose(data, Loader=yaml.SafeLoader), {}):
        if ICONS.get(name.casefold().replace(" ", "")) != "aurora":
            continue
        for key, value in card.value:
            if key.value == "widget" or (key.value == "widgets" and shape(value) != expected):
                return False
    return True


def custom(original, ext, domain, stream_label=True):
    block = (HERE / ("store-link." + ext)).read_text().replace("__DOMAIN__", domain)
    block = block.replace("__STREAM_LABEL__", "on" if stream_label else "off")
    managed = BEGIN + "\n" + block + END
    if BEGIN in original or END in original:
        require(original.count(BEGIN) == original.count(END) == 1
                and original.index(BEGIN) < original.index(END), "Check Store link markers.")
        return original[:original.index(BEGIN)] + managed + original[original.index(END)+len(END):]
    require("aurora-store-link" not in original, "Store link already exists outside its markers.")
    return original + ("\n" if original and not original.endswith("\n") else "") + managed + "\n"


def shape(node):
    # Compare only our widgets, including types, duplicate fields, order of
    # mappings and exact header placement. Preserve unrelated user widgets.
    if isinstance(node, yaml.ScalarNode):
        return (node.tag, node.value)
    if isinstance(node, yaml.SequenceNode):
        return [shape(n) for n in node.value]
    pairs = {shape(k): shape(v) for k, v in node.value if isinstance(k, yaml.ScalarNode)}
    require(len(pairs) == len(node.value), "Duplicate service field.")
    return pairs


def cards(seq, groups, path=()):
    require(isinstance(seq, yaml.SequenceNode), "Expected a list of Homepage groups.")
    for item in seq.value:
        require(isinstance(item, yaml.MappingNode), "Expected a block of Homepage cards.")
        for key, value in item.value:
            require(isinstance(key, yaml.ScalarNode), "Expected a group or service name.")
            if isinstance(value, yaml.SequenceNode):
                groups.setdefault(key.value.casefold(), []).append((key, value))
                yield from cards(value, groups, path + (key.value.casefold(),))
            elif isinstance(value, yaml.MappingNode):
                yield path, key.value, value


UPDATE_MAPPING = """        - field: updates
          label: Updates
"""


def store_tile(domain):
    # Kept in sync with deploy/install.sh by dashboard_render_test.py.
    return f"""# aurora-store:tile begin
- Store:
    icon: /icons/aurorapro/store.svg
    href: https://store.{domain}
    description: Install apps from the catalog
    widget:
      type: customapi
      url: https://store.{domain}/api/summary
      refreshInterval: 30000
      mappings:
        - field: installed
          label: Installed
        - field: catalog
          label: Catalog
{UPDATE_MAPPING}# aurora-store:tile end
"""


def add_store_mapping(source, domain, card, edits):
    # Match only a managed two-count card. The renderer replaces or adds
    # the icon in this same pass, so compare the rest independently.
    pos = card.start_mark
    if not card.value or pos.column < 4:
        return
    pad = " " * (pos.column - 4)
    legacy = indent(store_tile(domain).replace(UPDATE_MAPPING, ""), pad)
    header, body = legacy.split(pad + "    icon: " + ICON.format("store") + "\n")
    start = pos.index - pos.column
    if start < len(header) or source[start - len(header):start] != header:
        return
    if card.value[0][0].value == "icon":
        newline = source.find("\n", start)
        if newline < 0:
            return
        start = newline + 1
    if source.startswith(body, start) or source[start:start + len(body)] == body.rstrip("\n"):
        at = start + body.index(pad + "# aurora-store:tile end")
        edits.append((at, at, indent(UPDATE_MAPPING, pad)))


def services(source, domain):
    # Compose only. Splice scalar values and new fields at YAML node positions
    # so comments, # stack markers and the spelling of unrelated keys survive.
    require(len(source) <= 1048576, "services.yaml is too large.")
    for token in yaml.scan(source):
        require(not isinstance(token, (yaml.AliasToken, yaml.AnchorToken)),
                "Expand YAML anchors before editing the dashboard.")
    edits = []
    seen = set()
    groups = {}
    entries = list(cards(yaml.compose(source, Loader=yaml.SafeLoader), groups))
    # In Homepage 2.8 the live dashboard has two Aurora cards. The one
    # below Apps remains a shortcut. Do not poll twice or rename either.
    aurora = [(path, node) for path, name, node in entries
              if ICONS.get(name.casefold().replace(" ", "")) == "aurora"]
    activity = [node for path, node in aurora if path == ("right now", "watching")]
    restore_watching = "watching" in groups and not activity and any(
        path == ("apps", "watch") for path, _ in aurora)
    if len(aurora) > 1:
        require(len(activity) == 1, "Multiple Aurora cards without a unique Watching card.")
    for path, name, card in entries:
        icon = ICONS.get(name.casefold().replace(" ", ""))
        if not icon:
            continue
        require(not card.flow_style and card.start_mark.column > 0,
                "Use block YAML for dashboard services.")
        require(all(isinstance(k, yaml.ScalarNode) for k, _ in card.value),
                "Unexpected service field.")
        fields = {k.value: v for k, v in card.value}
        require(len(fields) == len(card.value), "Duplicate service field.")
        pos = card.start_mark
        start = pos.index - pos.column
        require(not source[start:pos.index].strip(), "Expected indented service fields.")
        add = ""
        if "icon" in fields:
            old = fields["icon"]
            require(isinstance(old, yaml.ScalarNode) and old.start_mark.line == old.end_mark.line,
                    "Expected single-line icons.")
            space = " " if old.start_mark.index == old.end_mark.index else ""
            edits.append((old.start_mark.index, old.end_mark.index, space + ICON.format(icon)))
        else:
            add += "icon: " + ICON.format(icon) + "\n"
        if icon == "store":
            add_store_mapping(source, domain, card, edits)
        if icon == "aurora":
            if "href" not in fields:
                add += "href: https://" + domain + "\n"
        if icon == "aurora" and not restore_watching and (not activity or card is activity[0]):
            if "widgets" in fields:
                node = fields["widgets"]
                require(isinstance(node, yaml.SequenceNode) and not node.flow_style
                        and "widget" not in fields, "Use one block-style widgets list for Aurora.")
                managed = [w for w in node.value if isinstance(w, yaml.MappingNode)
                           and any(k.value == "url" and v.value == ENDPOINT for k, v in w.value)]
                if managed:
                    expected = yaml.compose(WIDGETS, Loader=yaml.SafeLoader)
                    require([shape(w) for w in managed] == shape(expected),
                            "Incomplete Aurora dashboard widget pair.")
                else:
                    first = node.start_mark
                    at = first.index - first.column
                    edits.append((at, at, indent(WIDGETS, " " * first.column)))
            elif "widget" in fields:
                # Convert a single widget to a list without changing its body.
                key = next(k for k, _ in card.value if k.value == "widget")
                widget = fields["widget"]
                require(isinstance(widget, yaml.MappingNode) and not widget.flow_style
                        and widget.start_mark.line > key.start_mark.line,
                        "Use a block-style Aurora widget.")
                edits.append((key.start_mark.index, key.end_mark.index, "widgets"))
                at = widget.start_mark.index - widget.start_mark.column
                pad = " " * (widget.start_mark.column - 2)
                edits.append((at, at, indent(WIDGETS, pad) + pad + "-\n"))
            else:
                add += "widgets:\n" + indent(WIDGETS, "  ")
        if add:
            edits.append((start, start, indent(add, " " * pos.column)))
        seen.add(icon)

    # A regenerated dashboard may be missing a managed tile. Insert at
    # the group's first line, before any stack-managed marker comments.
    def insert(options, block):
        for group in options:
            if group in groups:
                require(len(groups[group]) == 1, "Ambiguous dashboard group.")
                key, items = groups[group][0]
                require(not items.flow_style and key.start_mark.line < items.start_mark.line,
                        "Use a block list of services.")
                offset = source.index("\n", key.end_mark.index) + 1
                edits.append((offset, offset, indent(block, " " * items.start_mark.column)))
                return
        raise ValueError("No compatible dashboard group for the missing tile.")

    if "aurora" not in seen or restore_watching:
        require((restore_watching or "# stack:aurora" not in source)
                and "/api/service/dashboard" not in source,
                "Check existing Aurora card markers.")
        insert(("watching", "watch", "streaming"), (
            "- AuroraPro:\n    icon: /icons/aurorapro/aurora.svg\n"
            f"    href: https://{domain}\n    siteMonitor: https://{domain}/api/health\n"
            "    widgets:\n" + indent(WIDGETS, "      ")))
    if "store" not in seen:
        require("# aurora-store:tile" not in source and "https://store." not in source,
                "Check existing Store card markers.")
        insert(("run the server",), store_tile(domain))
    for start, end, replacement in sorted(edits, reverse=True):
        source = source[:start] + replacement + source[end:]
    require(source.count("{{HOMEPAGE_VAR_AURORA_DASHBOARD_KEY}}") == 2
            and source.count("/api/service/dashboard") == 2, "Incomplete Aurora dashboard widget pair.")
    require(len(source.encode()) <= 1048576, "Rendered services.yaml is too large.")
    yaml.compose(source, Loader=yaml.SafeLoader)
    return source


def render(folder, out, domain):
    require(re.fullmatch(r"[A-Za-z0-9-]+(?:[.][A-Za-z0-9-]+)+", domain), "Invalid domain.")
    data = services((folder / "services.yaml").read_text(), domain)
    require(services(data, domain) == data, "Unexpected layout. No stable edit possible.")
    files = {"services.yaml": data}
    for ext in ("js", "css"):
        name = "custom." + ext
        path = folder / name
        files[name] = custom(path.read_text() if path.exists() else "", ext, domain,
                             ext == "js" and stream_placeholder_safe(data))
    for name, text in files.items():
        with (out / name).open("x") as f:
            f.write(text)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--input", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--domain", required=True)
    args = parser.parse_args()
    try:
        render(args.input, args.output, args.domain)
    except (yaml.YAMLError, RecursionError, UnicodeError, OSError):
        sys.exit("Cannot render Homepage files. Check YAML, encoding and staging paths.")
    except ValueError as error:
        sys.exit(str(error))
