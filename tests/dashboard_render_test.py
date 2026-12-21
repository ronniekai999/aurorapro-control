"""Exercise the actual dashboard transformer against nested and flat layouts."""
import subprocess
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET
from pathlib import Path
from textwrap import indent

import yaml

DEPLOY = Path(__file__).resolve().parents[1] / "deploy"
sys.path.insert(0, str(DEPLOY / "dashboard"))
import render

DOMAIN = "media.example.org"
BASE = """# Comments and other services must survive.
- Apps:
    - Watch:
        # stack:plex begin
        - Plex:
            widget:
              key: "{{HOMEPAGE_VAR_PLEX_KEY}}"
        # stack:plex end
    - Run the server:
        - Tinyauth:
            icon: old.svg # keep this
            container: tinyauth
- Requests:
    - Newest requests:
        icon: seerr.png
    - Seerr:
        icon: seerr.png
    - Lumi:
        icon: mdi-star
        widget:
          url: http://lumi:8088/dashboard
"""


class Dashboard(unittest.TestCase):
    def render_twice(self, source):
        updated = render.services(source, DOMAIN)
        self.assertEqual(updated, render.services(updated, DOMAIN))
        self.assertEqual(updated.count("/api/service/dashboard"), 2)
        self.assertEqual(updated.count("Bearer {{HOMEPAGE_VAR_AURORA_DASHBOARD_KEY}}"), 2)
        self.assertEqual(updated.count("- Store:"), 1)
        return updated

    def test_regenerated(self):
        data = self.render_twice(BASE)
        self.assertIn("# stack:plex end", data)
        self.assertIn("{{HOMEPAGE_VAR_PLEX_KEY}}", data)
        self.assertIn("tinyauth.svg # keep this", data)
        self.assertIn("http://lumi:8088/dashboard", data)
        self.assertEqual(data.count("/icons/aurorapro/seerr.svg"), 2)
        for icon in set(render.ICONS.values()):
            self.assertIn(render.ICON.format(icon), data)
            ET.parse(DEPLOY / "dashboard/icons" / (icon + ".svg"))
        card = yaml.safe_load(data)[0]["Apps"][0]["Watch"][0]["AuroraPro"]
        self.assertEqual(card["href"], "https://" + DOMAIN)
        counts, streams = card["widgets"]
        self.assertEqual([x["field"] for x in counts["mappings"]], ["movies", "shows", "active_streams"])
        self.assertEqual(streams["mappings"], dict(items="streams", name="title", label="remaining"))
        for widget in card["widgets"]:
            self.assertEqual(widget["refreshInterval"], 15000)
            self.assertEqual(widget["url"], render.ENDPOINT)

    def test_store_counts(self):
        data = self.render_twice(BASE)
        store = yaml.safe_load(data)[0]["Apps"][1]["Run the server"][0]["Store"]
        self.assertEqual(store["widget"], {
            "type": "customapi", "url": f"https://store.{DOMAIN}/api/summary",
            "refreshInterval": 30000,
            "mappings": [{"field": name.lower(), "label": name}
                         for name in ("Installed", "Catalog", "Updates")],
        })

    def test_upgrade_only_the_managed_two_count_widget(self):
        current = self.render_twice(BASE)
        old = current.replace("                - field: updates\n                  label: Updates\n", "")
        self.assertNotEqual(current, old)
        for icon in ("/icons/aurorapro/store.svg", "mdi-storefront", "'mdi-storefront'",
                     '"/icons/aurorapro/store.svg"', "custom.svg"):
            with self.subTest(icon=icon):
                prior = old.replace("/icons/aurorapro/store.svg", icon)
                self.assertEqual(self.render_twice(prior), current)
        no_icon = old.replace("            icon: /icons/aurorapro/store.svg\n", "")
        self.assertEqual(self.render_twice(no_icon), current)
        # A flat server group can end with the managed card and no final newline.
        flat = "- Watch:\n    - Plex:\n        icon: plex.png\n- Run the server:\n"
        card = indent(render.store_tile(DOMAIN).rstrip(), "    ")
        prior = card.replace("            - field: updates\n              label: Updates\n", "")
        self.assertNotEqual(prior, card)
        self.assertTrue(self.render_twice(flat + prior).endswith(card))
        for custom in (old.replace("label: Catalog", "label: Library"),
                       old.replace("# aurora-store:tile", "# my tile"),
                       old.replace("refreshInterval: 30000", "refreshInterval: 60000")):
            self.assertEqual(self.render_twice(custom), custom)

    def test_homepage_280_layout(self):
        # Names, nesting and duplicates from the live server. No real settings.
        fixture = """- Right now:
    - Watching:
        - Emby:
            icon: emby.png
        - Plex:
            icon: plex.png
        - Aurora:
            icon: mdi-television-play
            siteMonitor: https://{{HOMEPAGE_VAR_DOMAIN}}/api/health
    - Requests:
        - Seerr:
            icon: old.png
        - Newest requests:
            icon: old.png
    - Lumi:
        - Lumi:
            icon: old.png
- Apps:
    - Watch:
        - Aurora:
            href: https://{{HOMEPAGE_VAR_DOMAIN}}
    - Run the server:
        - Store:
            icon: mdi-storefront
            widget:
              type: customapi
              url: https://store.media.example.org/api/summary
- Media apps:
    - Seerr:
        icon: old.png
- Server:
    - Tinyauth login:
        icon: old.png
"""
        result = self.render_twice(fixture)
        self.assertEqual(result.count("/icons/aurorapro/aurora.svg"), 2)
        self.assertEqual(result.count("/icons/aurorapro/seerr.svg"), 3)
        self.assertIn("/icons/aurorapro/tinyauth.svg", result)
        parsed = yaml.safe_load(result)
        watching = parsed[0]["Right now"][0]["Watching"][2]["Aurora"]
        self.assertEqual(len(watching["widgets"]), 2)
        self.assertIn("siteMonitor", watching)
        self.assertNotIn("widgets", parsed[1]["Apps"][0]["Watch"][0]["Aurora"])
        self.assertIn("https://store.media.example.org/api/summary", result)

    def test_missing_watching_card_does_not_convert_apps_shortcut(self):
        data = self.render_twice("""- Right now:
    - Watching:
        - Emby:
            icon: emby.png
- Apps:
    - Watch:
        - Aurora:
            href: https://media.example.org
    - Run the server:
        - Store:
            icon: mdi-storefront
""")
        activity, shortcut = data.split("- Apps:")
        self.assertEqual(activity.count("/api/service/dashboard"), 2)
        self.assertNotIn("widgets:", shortcut)
        self.assertIn("aurora.svg", shortcut)

    def test_reject_widget_drift(self):
        data = self.render_twice(BASE)
        for field in ["label: remaining", "Authorization:", "field: shows", "refreshInterval: 15000"]:
            with self.assertRaisesRegex(ValueError, "Incomplete Aurora"):
                render.services(data.replace(field, "wrong: value", 1), DOMAIN)

    def test_existing_widgets(self):
        for old in ["widget:\n          type: other", "widgets:\n          - type: other"]:
            data = self.render_twice(BASE + "- Streaming:\n    - Aurora Pro:\n        " + old + "\n")
            self.assertFalse(render.stream_placeholder_safe(data))
            widgets = yaml.safe_load(data)[-1]["Streaming"][0]["Aurora Pro"]["widgets"]
            self.assertEqual([w["type"] for w in widgets], ["customapi", "customapi", "other"])

    def test_unsafe_or_ambiguous_layout(self):
        for data in [BASE + "- Other:\n    - Aurora: {icon: a}\n",
                     BASE + "# aurora-store:tile begin\n", BASE.replace("Plex:", "Plex: &alias"),
                     BASE.replace("Watch:", "Unrecognized:")]:
            with self.assertRaises(ValueError):
                render.services(data, DOMAIN)

    def test_site_customizations(self):
        with tempfile.TemporaryDirectory() as tmp:
            before, after, again = [Path(tmp) / n for n in ("before", "after", "again")]
            for folder in (before, after, again):
                folder.mkdir()
            (before / "services.yaml").write_text(BASE)
            (before / "custom.js").write_text("// keep existing JS")
            render.render(before, after, DOMAIN)
            render.render(after, again, DOMAIN)
            for file in after.iterdir():
                self.assertEqual(file.read_bytes(), (again / file.name).read_bytes())
            js = (after / "custom.js").read_text()
            self.assertTrue(js.startswith("// keep existing JS\n"))
            self.assertIn("https://store.media.example.org/", js)
            self.assertIn('if ("on" !== "off") syncStreams();', js)
            self.assertIn('if ("off" !== "off") syncStreams();', render.custom("", "js", DOMAIN, False))
            self.assertNotIn("DASHBOARD_KEY", js)
            with self.assertRaises(ValueError):
                render.custom(render.END, "js", DOMAIN)
            with self.assertRaises(ValueError):
                render.render(before, again, 'bad.domain"')

    def test_store_reinstall_keeps_icon(self):
        installer = (DEPLOY / "install.sh").read_text()
        functions = installer.split("# >>> store_tile:")[1].split("\n", 1)[1].split("# <<< store_tile")[0]
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "services.yaml"
            path.write_text(self.render_twice(BASE))
            subprocess.run(["bash", "-c", "set -eu\n" + functions +
                            '\ntile_domain=$2; tile_change "$1" "$1.new"', "_", str(path), DOMAIN], check=True)
            self.assertEqual(path.read_bytes(), Path(str(path) + ".new").read_bytes())


if __name__ == "__main__":
    unittest.main()
