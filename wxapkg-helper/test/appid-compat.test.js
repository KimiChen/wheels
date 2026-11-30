import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { isWxAppid } from '../src/identity.js';
import { scanWxapkg } from '../src/scan.js';
import { isWxAppid as coreIsWxAppid } from '../src/decoder/core/utils/common.js';
import { extractWxid, validateWxid } from '../src/decoder/wxapkg/decrypt.js';
import { inspectWxapkg } from '../src/decoder/wxapkg/unpack.js';
import { buildWxapkg, encryptWxapkg } from '../test-support/wxapkg-fixture.js';

const execFileAsync = promisify(execFile);
const cliPath = fileURLToPath(new URL('../bin/wxapkg-helper.js', import.meta.url));
const source = Buffer.from('// synthetic game fixture\n'.repeat(80));
const plain = buildWxapkg([['game.js', source]]);

describe('AppID compatibility', () => {
  let root;

  beforeEach(async () => {
    root = await fs.mkdtemp(path.join(os.tmpdir(), 'wxapkg-appid-compat-'));
  });

  afterEach(async () => {
    await fs.rm(root, { recursive: true, force: true });
  });

  async function writePackage(directory, appid) {
    const dir = path.join(root, directory);
    await fs.mkdir(dir, { recursive: true });
    const file = path.join(dir, '__APP__.wxapkg');
    await fs.writeFile(file, appid ? encryptWxapkg(plain, appid) : plain);
    return file;
  }

  for (const hexLength of [14, 15, 16]) {
    it(`scans, filters and decrypts AppIDs with ${hexLength} hexadecimal characters`, async () => {
      const appid = `wx${'1234567890abcdef'.slice(0, hexLength)}`;
      const file = await writePackage(path.join(appid, '1'), appid);
      const result = await scanWxapkg({ roots: [root], appid: ` ${appid.toUpperCase()} ` });

      assert.equal(result.candidates.length, 1);
      assert.equal(result.candidates[0].identity.appid, appid);
      assert.equal(result.filters.appid, appid);
      assert.equal(coreIsWxAppid(` ${appid.toUpperCase()} `), true);
      assert.equal(isWxAppid(` ${appid.toUpperCase()} `), true);
      assert.equal(extractWxid(file), appid);
      assert.equal(extractWxid(`C:\\cache\\${appid}\\1\\__APP__.wxapkg`), appid);

      const automatic = await inspectWxapkg(file);
      assert.equal(automatic.wxid, appid);
      assert.deepEqual(automatic.files[0].data, source);

      const explicitFile = await writePackage('unlabelled', appid);
      const explicit = await inspectWxapkg(explicitFile, { wxid: ` ${appid} ` });
      assert.equal(explicit.wxid, appid);
      assert.deepEqual(explicit.files[0].data, source);
    });
  }

  it('recognizes short AppIDs from metadata without an AppID path segment', async () => {
    for (const hexLength of [14, 15, 16]) {
      const appid = `wx${'abcdef0123456789'.slice(0, hexLength)}`;
      const file = await writePackage(`metadata-${hexLength}`);
      await fs.writeFile(path.join(path.dirname(file), 'appinfo.json'), JSON.stringify({
        appid: appid.toUpperCase(),
        miniGameName: `合成游戏 ${hexLength}`
      }));

      const result = await scanWxapkg({ roots: [path.dirname(file)], appid });
      assert.equal(result.candidates.length, 1);
      assert.equal(result.candidates[0].identity.appid, appid);
      assert.match(result.candidates[0].identity.appidSource, /^metadata:/);
      assert.equal(result.candidates[0].identity.name, `合成游戏 ${hexLength}`);
    }
  });

  it('preserves AppID casing when deriving decryption keys', async () => {
    for (const hexLength of [14, 15, 16]) {
      const appid = `WX${'ABCDEF0123456789'.slice(0, hexLength)}`;
      const file = await writePackage(path.join(appid, '1'), appid);
      assert.equal(validateWxid(` ${appid} `), appid);
      assert.equal(extractWxid(file), appid);
      const automatic = await inspectWxapkg(file);
      const explicit = await inspectWxapkg(file, { wxid: ` ${appid} ` });
      assert.equal(automatic.wxid, appid);
      assert.equal(explicit.wxid, appid);
      assert.deepEqual(automatic.files[0].data, source);
      assert.deepEqual(explicit.files[0].data, source);
    }
  });

  it('rejects unsupported lengths and non-hexadecimal IDs consistently', async () => {
    const invalid = [
      `wx${'a'.repeat(13)}`,
      `wx${'a'.repeat(17)}`,
      `wx${'a'.repeat(13)}g`,
      'not-an-appid',
      ''
    ];
    for (const value of invalid) {
      assert.equal(coreIsWxAppid(value), false, value);
      assert.equal(isWxAppid(value), false, value);
      assert.equal(extractWxid(`/cache/${value}/__APP__.wxapkg`), null, value);
      assert.throws(() => validateWxid(value), { code: 'ERR_WXAPKG_WXID' });
      if (value) {
        await assert.rejects(scanWxapkg({ roots: [root], appid: value }), /无效 appid/);
      }
    }
  });

  it('does not truncate invalid path or metadata tokens into shorter AppIDs', async () => {
    const valid = 'wx1234567890abcdef';
    const tokens = [
      `${valid}0`,
      `${valid}g`,
      `prefix${valid}`,
      'wx1234567890abc',
      'wx1234567890abcdg'
    ];
    for (const token of tokens) {
      const file = await writePackage(token);
      await fs.writeFile(path.join(path.dirname(file), 'appinfo.json'), JSON.stringify({ appid: token }));
      const result = await scanWxapkg({ roots: [path.dirname(file)] });
      assert.equal(result.candidates.length, 1);
      assert.equal(result.candidates[0].identity.appid, null, token);
    }
  });

  it('accepts short AppIDs through CLI scan and explicit decryption options', async () => {
    const appid = 'wxabcdef01234567';
    const file = await writePackage('input', appid);
    await fs.writeFile(path.join(path.dirname(file), 'appinfo.json'), JSON.stringify({ appid }));
    const scanned = await execFileAsync(process.execPath, [
      cliPath, 'scan', '--root', path.dirname(file), '--appid', appid, '--json'
    ]);
    assert.equal(JSON.parse(scanned.stdout).candidates[0].identity.appid, appid);

    const output = path.join(root, 'output');
    await execFileAsync(process.execPath, [
      cliPath, 'decode', file, '--wxid', appid, '--unpack-only', '--yes', '--out', output
    ]);
    assert.deepEqual(await fs.readFile(path.join(output, 'game.js')), source);
  });
});
