import unittest

from extract_restconf_diagnostic import extract_details


class ExtractRestconfDiagnosticTest(unittest.TestCase):
    def test_extracts_only_safe_tag_and_schema_path(self) -> None:
        lines = [
            "scenario-multi: ::cvk-restconf-detail:: tag=missing-element "
            "path=/Cisco-IOS-XE-app-hosting-cfg:apps/app[*]/run-opts",
            "scenario-multi: ::cvk-restconf-detail:: tag=missing-element "
            "path=/Cisco-IOS-XE-app-hosting-cfg:apps/app[*]/run-opts",
            "raw RESTCONF error-message contains SECRET_SENTINEL",
            "::cvk-restconf-detail:: tag=remote-tag "
            "path=/Cisco-IOS-XE-app-hosting-cfg:apps/app[*]",
            "::cvk-restconf-detail:: tag=missing-element "
            "path=/Cisco-IOS-XE-app-hosting-cfg:apps/app[name='SECRET_SENTINEL']",
        ]

        self.assertEqual(
            extract_details(lines),
            [
                {
                    "tag": "missing-element",
                    "path": "/Cisco-IOS-XE-app-hosting-cfg:apps/app[*]/run-opts",
                }
            ],
        )

    def test_rejects_non_schema_paths(self) -> None:
        lines = [
            "::cvk-restconf-detail:: tag=missing-element path=https://device/path",
            "::cvk-restconf-detail:: tag=missing-element path=/module:apps/../leaf",
            "::cvk-restconf-detail:: tag=missing-element path=/module:apps//leaf",
        ]

        self.assertEqual(extract_details(lines), [])


if __name__ == "__main__":
    unittest.main()
