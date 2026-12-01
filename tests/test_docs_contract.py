import re
import tempfile
import unittest
from contextlib import redirect_stderr
from io import StringIO
from pathlib import Path
from unittest import mock

import yaml

from homelab_backup import config, manifest


ROOT = Path(__file__).resolve().parents[1]
GUIDE = ROOT / 'docs' / 'GUIDE.md'


def guide_yaml_documents():
    text = GUIDE.read_text(encoding='utf-8')
    blocks = re.findall(r'^```yaml\n(.*?)^```$', text, re.M | re.S)
    return [
        yaml.safe_load(block) for block in blocks
        if block.startswith('version: 1\n')
    ]


class DocsContractTests(unittest.TestCase):
    def test_guide_service_example_is_accepted_by_runtime_validator(self):
        values = [v for v in guide_yaml_documents() if 'service' in v]
        self.assertEqual(len(values), 1)
        with tempfile.TemporaryDirectory() as tmp:
            values[0]['_path'] = str(Path(tmp) / 'backup.yaml')
            values[0]['_dir'] = tmp
            self.assertTrue(manifest.validate_manifest(values[0]))

    def test_guide_global_example_is_accepted_by_runtime_validator(self):
        values = [v for v in guide_yaml_documents() if 'host_id' in v]
        self.assertEqual(len(values), 1)
        with tempfile.TemporaryDirectory() as tmp:
            config_path = Path(tmp) / 'config.yaml'
            config_path.touch()
            with mock.patch.object(config, 'CFG', config_path), \
                    mock.patch.object(
                        config, 'load_yaml', return_value=values[0],
                    ), \
                    redirect_stderr(StringIO()):
                self.assertEqual(config.cfg()['host_id'], 'server-a')

    def test_all_documented_service_examples_are_runtime_valid(self):
        for source in sorted((ROOT / 'examples').glob('*.backup.yaml')):
            value = yaml.safe_load(source.read_text(encoding='utf-8'))
            with self.subTest(source=source.name), tempfile.TemporaryDirectory() as tmp:
                value['_path'] = str(Path(tmp) / 'backup.yaml')
                value['_dir'] = tmp
                self.assertTrue(manifest.validate_manifest(value))

    def test_guide_references_existing_example_files(self):
        text = GUIDE.read_text(encoding='utf-8')
        names = set(re.findall(r'`(examples/[^`*]+\.backup\.yaml)`', text))
        self.assertTrue(names)
        for name in sorted(names):
            with self.subTest(name=name):
                self.assertTrue((ROOT / name).is_file())


if __name__ == '__main__':
    unittest.main()
