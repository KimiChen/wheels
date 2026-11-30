import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { getDefaultSearchRoots } from '../src/paths.js';
import { scanWxapkg } from '../src/scan.js';

const appid = 'wx0123456789abcdef';
let home;

describe('default cache roots', () => {
  beforeEach(async () => {
    home = await fs.mkdtemp(path.join(os.tmpdir(), 'wxapkg-helper-paths-'));
  });

  afterEach(async () => {
    await fs.rm(home, { recursive: true, force: true });
  });

  it('finds macOS packages across current and legacy cache layouts', async () => {
    const data = path.join(home, 'Library', 'Containers', 'com.tencent.xinWeChat', 'Data');
    const radium = path.join(data, 'Documents', 'app_data', 'radium');
    const dirs = [
      path.join(radium, 'users', 'user-a', 'applet', 'packages', appid, '1'),
      path.join(radium, 'users', 'user-a', 'playable', 'data', 'usr', '__pkg__', 'app', appid, '1'),
      path.join(radium, 'Applet', 'packages', appid, '1'),
      path.join(data, '.wxapplet', 'packages', appid, '1'),
      path.join(home, 'Library', 'Group Containers', '5A4RE8SF68.com.tencent.xinWeChat',
        'Library', 'Caches', 'xinWeChat', 'user-a', 'WeApp', 'LocalCache', 'release', appid, '1')
    ];
    const expected = await createPackages(dirs);
    const result = await scanWxapkg({ roots: getDefaultSearchRoots({}, 'darwin', home) });

    assert.deepEqual(result.packages.map(item => item.path).sort(), expected.sort());
    assert.equal(result.candidates.length, dirs.length);
    assert.ok(result.candidates.every(candidate => candidate.packageCount === 1));
  });

  it('finds Windows legacy and radium packages once without overlapping default roots', async () => {
    const env = {
      APPDATA: path.join(home, 'AppData', 'Roaming'),
      LOCALAPPDATA: path.join(home, 'AppData', 'Local'),
      USERPROFILE: home
    };
    const radium = path.join(env.APPDATA, 'Tencent', 'xwechat', 'radium');
    const dirs = [
      path.join(home, 'Documents', 'WeChat Files', 'Applet', appid, '1'),
      path.join(radium, 'Applet', 'packages', appid, '1'),
      path.join(radium, 'users', 'user-a', 'applet', 'packages', appid, '1')
    ];
    const expected = await createPackages(dirs);
    const roots = getDefaultSearchRoots(env, 'win32', home);
    const result = await scanWxapkg({ roots });

    assert.deepEqual(result.packages.map(item => item.path).sort(), expected.sort());
    assert.equal(result.candidates.length, dirs.length);
    assert.ok(result.candidates.every(candidate => candidate.packageCount === 1));
    assert.ok(roots.includes(path.join(home, 'Documents', 'WeChat Files')));
    assert.equal(roots.includes(path.join(home, 'Documents', 'WeChat Files', 'Applet')), false);
  });
});

async function createPackages(dirs) {
  return Promise.all(dirs.map(async dir => {
    await fs.mkdir(dir, { recursive: true });
    const file = path.join(dir, '__APP__.wxapkg');
    await fs.writeFile(file, 'synthetic package', 'utf8');
    return file;
  }));
}
