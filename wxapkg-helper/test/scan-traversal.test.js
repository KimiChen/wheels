import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, it } from 'node:test';
import assert from 'node:assert/strict';
import { scanWxapkg } from '../src/scan.js';
import { printScanResults, toJsonSafeResult } from '../src/report.js';

describe('scan traversal regressions', () => {
  let root;

  beforeEach(async () => {
    root = await fs.mkdtemp(path.join(os.tmpdir(), 'wxapkg-traversal-'));
  });

  afterEach(async () => {
    await fs.rm(root, { recursive: true, force: true });
  });

  async function makePackage(relativePath) {
    const file = path.join(root, relativePath);
    await fs.mkdir(path.dirname(file), { recursive: true });
    await fs.writeFile(file, 'fixture');
    return file;
  }

  it('counts each package once across parent, child and file roots in either order', async () => {
    const file = await makePackage('Applet/wx0123456789abcdef/1/__APP__.wxapkg');
    const roots = [path.join(root, 'Applet'), root, file];

    for (const orderedRoots of [roots, [...roots].reverse()]) {
      const result = await scanWxapkg({ roots: orderedRoots });
      assert.equal(result.packages.length, 1);
      assert.equal(result.candidates.length, 1);
      assert.equal(result.candidates[0].packageCount, 1);
      assert.equal(result.candidates[0].mainCount, 1);
      assert.equal(result.candidates[0].totalSize, Buffer.byteLength('fixture'));
    }
  });

  it('preserves the depth allowance of an explicitly supplied nested root', async () => {
    const file = await makePackage('Applet/wx0123456789abcdef/1/__APP__.wxapkg');
    const nestedRoot = path.dirname(path.dirname(file));
    const shallow = await scanWxapkg({ roots: [root], maxDepth: 1 });
    assert.equal(shallow.packages.length, 0);

    for (const roots of [[root, nestedRoot], [nestedRoot, root]]) {
      const result = await scanWxapkg({ roots, maxDepth: 1 });
      assert.deepEqual(result.packages.map((item) => item.path), [file]);
    }
  });

  for (const code of ['EACCES', 'EPERM']) {
    it(`reports ${code} on a root directory in text and JSON`, async (t) => {
      const readdir = fs.readdir.bind(fs);
      t.mock.method(fs, 'readdir', async (directory, ...args) => {
        if (directory === root) {
          throw Object.assign(new Error('directory access denied'), { code });
        }
        return readdir(directory, ...args);
      });

      const result = await scanWxapkg({ roots: [root] });
      assert.equal(result.packages.length, 0);
      assert.equal(result.rootErrors.length, 0);
      assert.deepEqual(result.scanErrors, [{ root, path: root, code, message: 'directory access denied' }]);
      const json = JSON.parse(JSON.stringify(toJsonSafeResult(result)));
      assert.deepEqual(json.scanErrors, result.scanErrors);

      const output = [];
      t.mock.method(console, 'log', (line) => output.push(line));
      printScanResults(result);
      const text = output.join('\n');
      assert.match(text, /读取失败（扫描结果可能不完整）/);
      assert.match(text, new RegExp(code));
      assert.match(text, /请检查目录读取权限/);
      assert.match(text, /请先处理上方读取错误/);
      assert.doesNotMatch(text, /可以用 --include-public-lib/);
    });
  }

  it('keeps accessible packages when another subtree cannot be read', async (t) => {
    const file = await makePackage('readable/__APP__.wxapkg');
    const blocked = path.join(root, 'blocked');
    await fs.mkdir(blocked);
    const readdir = fs.readdir.bind(fs);
    t.mock.method(fs, 'readdir', async (directory, ...args) => {
      if (directory === blocked) {
        throw Object.assign(new Error('subdirectory access denied'), { code: 'EACCES' });
      }
      return readdir(directory, ...args);
    });

    const result = await scanWxapkg({ roots: [root] });
    assert.deepEqual(result.packages.map((item) => item.path), [file]);
    assert.deepEqual(result.scanErrors, [{ root, path: blocked, code: 'EACCES', message: 'subdirectory access denied' }]);
    assert.equal(result.candidates.length, 1);
  });

  it('preserves permission error codes when a root cannot be inspected', async (t) => {
    const stat = fs.stat.bind(fs);
    t.mock.method(fs, 'stat', async (file, ...args) => {
      if (file === root) {
        throw Object.assign(new Error('root access denied'), { code: 'EPERM' });
      }
      return stat(file, ...args);
    });

    const result = await scanWxapkg({ roots: [root] });
    assert.deepEqual(result.rootErrors, [{ root, code: 'EPERM', message: 'root access denied' }]);
    assert.deepEqual(result.scanErrors, []);
    const output = [];
    t.mock.method(console, 'log', (line) => output.push(line));
    printScanResults(result);
    assert.match(output.join('\n'), /请检查目录读取权限/);
    assert.match(output.join('\n'), /请先处理上方读取错误/);
  });

  it('reports package read errors while tolerating packages removed during cache updates', async (t) => {
    const unreadable = await makePackage('blocked/__APP__.wxapkg');
    const removed = await makePackage('removed/__APP__.wxapkg');
    const readable = await makePackage('readable/__APP__.wxapkg');
    const stat = fs.stat.bind(fs);
    t.mock.method(fs, 'stat', async (file, ...args) => {
      if (file === unreadable || file === removed) {
        throw Object.assign(new Error('cannot inspect package'), {
          code: file === unreadable ? 'EACCES' : 'ENOENT'
        });
      }
      return stat(file, ...args);
    });

    const result = await scanWxapkg({ roots: [root] });
    assert.deepEqual(result.packages.map((item) => item.path), [readable]);
    assert.deepEqual(result.scanErrors, [{ root, path: unreadable, code: 'EACCES', message: 'cannot inspect package' }]);
  });
});
