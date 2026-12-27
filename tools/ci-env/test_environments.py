import contextlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import environments  # noqa: E402


def artifact(run, created, branch='main', head=1, expired=False):
    return {'created_at': created, 'expired': expired,
            'workflow_run': {'id': run, 'head_branch': branch, 'head_repository_id': head, 'repository_id': 1}}


class TrustedRun(unittest.TestCase):
    def test_takes_the_newest_one_of_main(self):
        found = environments.trusted_run([artifact(1, '2026-01-01'), artifact(3, '2026-01-03'), artifact(2, '2026-01-02')], 'main')
        self.assertEqual(found, (3, '2026-01-03'))

    def test_refuses_pull_requests_forks_and_expired_ones(self):
        for refused in (artifact(1, '2026-01-01', branch='fix/x'), artifact(1, '2026-01-01', head=2),
                        artifact(1, '2026-01-01', head=None), artifact(1, '2026-01-01', expired=True)):
            self.assertIsNone(environments.trusted_run([refused], 'main'))


class Resolve(unittest.TestCase):
    def resolve(self, wanted, stored, fresh=False):
        with contextlib.redirect_stdout(io.StringIO()):
            found = environments.resolve(wanted, fresh, 'main', 99,
                                         lambda name: [artifact(7, '2026-01-01')] if any(each in name for each in stored) else [])
        return {name: json.loads(value) if name != 'key' else value for name, value in found.items()}

    def test_reuses_what_main_built(self):
        found = self.resolve('linux-x64/go wsl2', ['linux-x64-go', 'wsl2-base', 'wsl2-clis'])
        self.assertEqual((found['build'], found['build-wsl']), ([], []))
        self.assertEqual({each['run'] for each in found['sources'].values()}, {7})

    def test_builds_every_wanted_layer_of_a_machine_that_misses_one(self):
        found = self.resolve('linux-x64/go linux-x64/clis macos-arm64/go', ['linux-x64-go', 'macos-arm64-go'])
        self.assertEqual(found['build'], [{'machine': 'linux-x64', 'runner': 'ubuntu-latest', 'layers': ['go', 'clis']}])
        self.assertEqual({name: each['run'] for name, each in found['sources'].items()},
                         {'linux-x64/go': 99, 'linux-x64/clis': 99, 'macos-arm64/go': 7})

    def test_fresh_reuses_nothing(self):
        found = self.resolve('wsl1', ['wsl1'], fresh=True)
        self.assertEqual([each['machine'] for each in found['build-wsl']], ['wsl1'])

    def test_every_layer_a_workflow_names_exists(self):
        for name in ('ci.yml', 'platforms.yml'):
            text = (environments.ROOT / '.github/workflows' / name).read_text(encoding='utf-8')
            for layers in re.findall(r'^\s+layers: ([a-z][^$\n]*)$', text, re.MULTILINE):
                self.assertTrue(environments.wanted_layers(layers))


class Key(unittest.TestCase):
    def test_follows_install_definitions_only(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for path in ('.github/workflows/environments.yml', 'tools/ci-env/a.sh', 'tools/e2e/install_clis.py'):
                (root / path).parent.mkdir(parents=True, exist_ok=True)
                (root / path).write_text('one')
            (root / 'clis/x').mkdir(parents=True)
            cli = root / 'clis/x/cli.toml'
            cli.write_text('command = "x"\nlabel = "a"\n[install]\nunix = "one"\n')
            (root / 'go.mod').write_text('module m\n\ngo 1.27.5\n')
            first = environments.key(root)
            cli.write_text('command = "x"\nlabel = "b"\n[install]\nunix = "one"\n')
            (root / 'go.mod').write_text('module m\n\ngo 1.27.5\n\nrequire a/b v1.0.0\n')
            self.assertEqual(environments.key(root), first)
            cli.write_text('command = "x"\nlabel = "b"\n[install]\nunix = "two"\n')
            second = environments.key(root)
            (root / 'tools/ci-env/a.sh').write_text('two')
            self.assertEqual(len({first, second, environments.key(root)}), 3)


@unittest.skipUnless(shutil.which('zstd'), 'needs zstd')
class Layer(unittest.TestCase):
    def test_restores_what_an_installation_added_and_changed(self):
        with tempfile.TemporaryDirectory() as folder:
            root, out = Path(folder) / 'machine', Path(folder) / 'layer'
            root.mkdir()
            (root / 'kept').write_text('kept')
            (root / 'profile').write_text('before')

            def layer(*args, **env):
                return subprocess.run([sys.executable, HERE / 'layer.py', *args], check=True, capture_output=True,
                                      text=True, env=dict(os.environ, **env))
            layer('snapshot', '--out', f'{folder}/before.json', str(root))
            (root / 'profile').write_text('after!')
            (root / 'empty').mkdir()
            (root / 'bin').mkdir()
            (root / 'bin/tool').write_text('é')
            (root / 'bin/tool').chmod(0o755)
            (root / 'bin/link').symlink_to('tool')
            layer('pack', '--since', f'{folder}/before.json', '--out', str(out), '--search-path', '/first', '--search-path', '/second')
            for path in ('bin/link', 'bin/tool', 'kept'):
                (root / path).unlink()
            (root / 'bin').rmdir()
            (root / 'empty').rmdir()
            (root / 'profile').write_text('before')
            layer('restore', str(out), GITHUB_PATH=f'{folder}/path')
            self.assertEqual((root / 'profile').read_text(), 'after!')
            self.assertEqual((root / 'bin/link').read_text(), 'é')
            self.assertTrue(os.access(root / 'bin/tool', os.X_OK))
            self.assertTrue((root / 'empty').is_dir())
            self.assertFalse((root / 'kept').exists())
            self.assertEqual((Path(folder) / 'path').read_text(), '/second\n/first\n')


if __name__ == '__main__':
    unittest.main()
