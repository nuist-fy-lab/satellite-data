import {execFileSync, spawnSync} from 'node:child_process';
import {extname} from 'node:path';

const moduleSyntax = [process.execPath, '--check', '--input-type=module'];
const checks = new Map([
  ['.go', ['gofmt']],
  ['.js', moduleSyntax],
  ['.mjs', moduleSyntax],
  ['.cjs', [process.execPath, '--check', '--input-type=commonjs']],
  ['.sh', ['bash', '-n']],
]);
const pythonSyntax = `
import ast
import sys

if sys.version_info < (3, 11):
    sys.exit("Python 3.11 or newer is required. Set SATELLITE_DEPLOY_PYTHON if needed.")
name = sys.argv[1]
tree = ast.parse(sys.stdin.buffer.read(), filename=name, feature_version=(3, 11))
compile(tree, name, "exec")
`;

function git(...args) {
  return execFileSync('git', args, {maxBuffer: Infinity});
}

function pythonCommand() {
  return process.env.SATELLITE_DEPLOY_PYTHON ||
    (spawnSync('python3.11', ['--version'], {stdio: 'ignore'}).status === 0 ? 'python3.11' : 'python3');
}

// Raw records give the staged mode and blob ID even for partial commits.
const entries = git('diff', '--cached', '--raw', '--no-abbrev', '--no-renames', '--diff-filter=AMT', '-z').toString().split('\0');
let python;
for (let i = 0; i + 1 < entries.length; i += 2) {
  const [, mode, , blob] = entries[i].split(' ');
  if (!mode.startsWith('100')) continue;
  const path = entries[i + 1];
  const extension = extname(path);
  let check = checks.get(extension);
  if (extension === '.py') {
    python ??= pythonCommand();
    check = [python, '-c', pythonSyntax, path];
  } else if (path === '.husky/pre-commit') {
    check = ['sh', '-n'];
  }
  if (!check) continue;

  const [command, ...args] = check;
  const source = git('cat-file', 'blob', blob);
  const result = spawnSync(command, args, {input: source, maxBuffer: Infinity});
  if (result.status !== 0) {
    console.error(`Check failed for staged ${path}`);
    console.error(result.error?.message || result.stderr.toString().trim() || `${command} exited with ${result.signal || result.status}`);
    process.exitCode = 1;
  } else if (extension === '.go' && !source.equals(result.stdout)) {
    console.error(`Staged ${path} needs gofmt. Format it and stage the changes again.`);
    process.exitCode = 1;
  }
}
