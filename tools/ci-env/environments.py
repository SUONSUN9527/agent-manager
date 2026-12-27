#!/usr/bin/env python3
"""Finds the prebuilt test environments a workflow run can reuse, and names the ones it has to build.

An environment is a machine and its layers, each stored as a workflow artifact named after what defines it. Only
artifacts of this repository's main branch are reused. A pull request that changes a definition builds its own
copy, which no other run reads. Python 3.11+ standard library and the gh program only.
"""
import argparse
import hashlib
import json
import os
import shutil
import subprocess
import time
import tomllib
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from layer import restore

ROOT = Path(__file__).resolve().parents[2]
MACHINES = {
    'linux-x64': ('ubuntu-latest', ('go', 'mux', 'checks', 'clis')),
    'linux-arm64': ('ubuntu-26.04-arm', ('go', 'clis')),
    'macos-arm64': ('macos-latest', ('go', 'mux', 'clis')),
    'macos-x64': ('macos-26-intel', ('go', 'mux', 'clis')),
    'windows-x64': ('windows-latest', ('go', 'mux', 'clis')),
    'windows-arm64': ('windows-11-arm', ('go', 'mux', 'clis')),
    'wsl2': ('windows-latest', ('base', 'clis')),
    'wsl1': ('windows-latest', ('ssh',)),
}
DEFINED_BY = ('.github/workflows/environments.yml', 'tools/ci-env/*.py', 'tools/ci-env/*.sh', 'tools/ci-env/*.ps1',
              'tools/e2e/install_clis.py')


def key(root=ROOT):
    """Changes when an install definition does. Session code and tests do not count."""
    digest = hashlib.sha256()
    for pattern in DEFINED_BY:
        for path in sorted(root.glob(pattern)):
            if not path.name.startswith('test_'):
                digest.update(path.relative_to(root).as_posix().encode() + b'\0' + path.read_bytes().replace(b'\r', b''))
    for path in sorted(root.glob('clis/*/cli.toml')):
        definition = tomllib.loads(path.read_text(encoding='utf-8'))
        digest.update(json.dumps([path.parent.name, definition['command'], definition.get('not_on_windows'),
                                  definition['install']], sort_keys=True).encode())
    digest.update(next(line for line in (root / 'go.mod').read_text().splitlines() if line.startswith('go ')).encode())
    return digest.hexdigest()[:16]


def artifact(machine, layer, current):
    return f'env-{machine}-{layer}-{current}'


def wanted_layers(wanted):
    """'linux-x64/go wsl2' is one layer of the first machine and all of the second."""
    layers = []
    for each in wanted.split():
        machine, _, layer = each.partition('/')
        known = MACHINES[machine][1]
        if layer and layer not in known:
            raise SystemExit(f'{machine} has no layer {layer}')
        layers += [(machine, layer)] if layer else [(machine, every) for every in known]
    return layers


def trusted_run(artifacts, branch):
    """The run behind the newest artifact that main built. A fork can name its branch main too."""
    usable = [each for each in artifacts if not each['expired'] and each['workflow_run']['head_branch'] == branch and
              each['workflow_run']['head_repository_id'] == each['workflow_run']['repository_id']]
    newest = max(usable, key=lambda each: each['created_at'], default=None)
    return newest and (newest['workflow_run']['id'], newest['created_at'])


def named(name):
    found = subprocess.run(['gh', 'api', f'repos/{os.environ["GITHUB_REPOSITORY"]}/actions/artifacts?per_page=100&name={name}'],
                           check=True, capture_output=True, text=True)
    return json.loads(found.stdout)['artifacts']


def resolve(wanted, fresh, branch, run, find=named):
    current = key()
    sources = {}
    layers = wanted_layers(wanted)
    found = {each: None if fresh else trusted_run(find(artifact(*each, current)), branch) for each in layers}
    # The CLIs are tried out on the machine that builds them, which needs its other layers.
    building = {machine for (machine, _), reusable in found.items() if not reusable}
    for machine, layer in layers:
        reused = machine not in building
        sources[f'{machine}/{layer}'] = {'name': artifact(machine, layer, current),
                                         'run': found[machine, layer][0] if reused else run}
        print(f'{machine}/{layer}: ' + ('reused from run {}, built {}'.format(*found[machine, layer]) if reused
                                        else 'built in this run'))
    build = [{'machine': machine, 'runner': MACHINES[machine][0],
              'layers': [layer for each, layer in layers if each == machine]} for machine in sorted(building)]
    return {'key': current, 'sources': json.dumps(sources),
            'build': json.dumps([each for each in build if not each['machine'].startswith('wsl')]),
            'build-wsl': json.dumps([each for each in build if each['machine'].startswith('wsl')])}


def download(layer, source, folder):
    for wait in (0, 10, 30):
        time.sleep(wait)
        done = subprocess.run(['gh', 'run', 'download', str(source['run']), '--repo', os.environ['GITHUB_REPOSITORY'],
                               '--name', source['name'], '--dir', str(folder)], capture_output=True, text=True)
        if done.returncode == 0:
            return folder
        shutil.rmtree(folder, ignore_errors=True)
    raise SystemExit(f'{layer} from run {source["run"]}: {done.stderr.strip()}')


def use(sources, layers, folder):
    if not sources:
        raise SystemExit('The environments job did not finish. Its log says why.')
    began = time.monotonic()
    with ThreadPoolExecutor(4) as pool:
        folders = list(pool.map(lambda each: download(each, json.loads(sources)[each], folder / each.replace('/', '-')),
                                layers.split()))
    print(f'downloaded in {time.monotonic() - began:.0f}s')
    for each in folders:
        if (each / 'layer.json').exists():
            restore(each)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    commands.add_parser('key')
    each = commands.add_parser('resolve')
    each.add_argument('--layers', required=True)
    each.add_argument('--branch', default='main')
    each.add_argument('--run', type=int, required=True)
    each = commands.add_parser('use')
    each.add_argument('--layers', required=True)
    each.add_argument('--folder', type=Path, required=True)
    args = parser.parse_args()
    if args.command == 'key':
        print(key())
        return
    if args.command == 'use':
        use(os.environ['SOURCES'], args.layers, args.folder)
        return
    with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as out:
        for name, value in resolve(args.layers, os.environ.get('FRESH') == 'true', args.branch, args.run).items():
            out.write(f'{name}={value}\n')


if __name__ == '__main__':
    main()
