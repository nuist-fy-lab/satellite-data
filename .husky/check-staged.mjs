import {execFileSync, spawnSync} from 'node:child_process';
import {existsSync, readFileSync} from 'node:fs';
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
// Also reject local-only files added with git add -f.
const staged = entries.filter((_, index) => index % 2 === 1);
if (staged.length) {
  const ignored = spawnSync('git', ['check-ignore', '--no-index', '--stdin', '-z'], {
    input: staged.join('\0') + '\0', maxBuffer: Infinity,
  });
  if (ignored.status !== 1) {
    console.error(ignored.status === 0 ? 'Unstage ignored files before committing.' : 'Unable to check ignored files.');
    process.exit(1);
  }
}

const terms = existsSync('.private-terms')
  ? readFileSync('.private-terms', 'utf8').split(/\r?\n/).map(t => t.trim().toLowerCase()).filter(Boolean)
  : [];
let python;
for (let i = 0; i + 1 < entries.length; i += 2) {
  const [, mode, , blob] = entries[i].split(' ');
  const path = entries[i + 1];
  const source = mode === '160000' ? null : git('cat-file', 'blob', blob);
  if (terms.length && source) {
    const text = path.toLowerCase() + '\n' + source.toString().toLowerCase();
    if (terms.some(term => text.includes(term))) {
      console.error('Private site identifier detected in staged content. Review the index locally.');
      process.exit(1);
    }
  }
  if (!mode.startsWith('100')) continue;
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
