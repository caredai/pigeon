// Local Nx plugin: every go.mod under apps/ or libs/ is one Nx project.
// Targets: build, test, lint, tidy-check, buf-lint where buf.yaml exists,
// buf-gen-check where buf.gen.yaml exists, and sqlc-check where sqlc.yaml
// exists.
// Dependencies come from relative `replace` directives in go.mod.
'use strict';

const fs = require('node:fs');
const path = require('node:path');

const GO_MOD_GLOB = '{apps,libs}/**/go.mod';

function projectName(root) {
  // apps/server -> server, libs/runtime/neonvm -> runtime-neonvm
  return root.split('/').slice(1).join('-');
}

function goTargets(root, hasBuf, hasBufGen, hasSqlc) {
  const run = (command) => ({
    executor: 'nx:run-commands',
    options: { command, cwd: root, env: { CGO_ENABLED: '0' } },
  });
  const targets = {
    build: run('go build ./...'),
    test: run('go test ./...'),
    lint: run('golangci-lint run --allow-parallel-runners ./...'),
    'tidy-check': {
      executor: 'nx:run-commands',
      options: { command: 'go mod tidy -diff', cwd: root, env: { GOWORK: 'off', CGO_ENABLED: '0' } },
    },
  };
  if (hasBuf) {
    targets['buf-lint'] = run('buf lint && buf format --diff --exit-code');
  }
  if (hasBufGen) {
    // Fails if anything buf generate writes (gen/, openapi/) is stale:
    // regenerates into a temporary directory and compares.
    targets['buf-gen-check'] = run(
      'tmp=$(mktemp -d) && trap \'rm -rf "$tmp"\' EXIT && buf generate -o "$tmp" && ' +
        'for d in "$tmp"/*; do diff -r "$d" "$(basename "$d")" || exit 1; done',
    );
  }
  if (hasSqlc) {
    // Fails if generated code is stale or a query no longer matches the schema.
    targets['sqlc-check'] = run('sqlc diff && sqlc vet');
  }
  return targets;
}

const createNodesFn = (configFiles, _options, context) =>
  configFiles.map((file) => {
    const root = path.posix.dirname(file);
    const hasBuf = fs.existsSync(path.join(context.workspaceRoot, root, 'buf.yaml'));
    const hasBufGen = fs.existsSync(path.join(context.workspaceRoot, root, 'buf.gen.yaml'));
    const hasSqlc = fs.existsSync(path.join(context.workspaceRoot, root, 'sqlc.yaml'));
    return [
      file,
      {
        projects: {
          [root]: {
            name: projectName(root),
            root,
            projectType: root.startsWith('apps/') ? 'application' : 'library',
            tags: ['lang:go'],
            targets: goTargets(root, hasBuf, hasBufGen, hasSqlc),
          },
        },
      },
    ];
  });

const createNodes = [GO_MOD_GLOB, createNodesFn];

function replaceTargets(goMod) {
  // Matches both `replace a => ../b` and lines inside a `replace ( … )` block.
  const out = [];
  const re = /^\s*(?:replace\s+)?\S+(?:\s+\S+)?\s+=>\s+(\.\.?\/\S*)\s*$/gm;
  let m;
  while ((m = re.exec(goMod)) !== null) out.push(m[1]);
  return out;
}

function createDependencies(_options, context) {
  const byRoot = new Map(
    Object.values(context.projects).map((p) => [p.root, p.name]),
  );
  const deps = [];
  for (const [name, project] of Object.entries(context.projects)) {
    const file = path.join(context.workspaceRoot, project.root, 'go.mod');
    if (!fs.existsSync(file)) continue;
    for (const rel of replaceTargets(fs.readFileSync(file, 'utf8'))) {
      const target = path.posix.normalize(path.posix.join(project.root, rel));
      const targetName = byRoot.get(target);
      if (targetName) {
        deps.push({
          source: name,
          target: targetName,
          type: 'static',
          sourceFile: `${project.root}/go.mod`,
        });
      }
    }
  }
  return deps;
}

module.exports = {
  name: '@pigeon/nx-go',
  createNodes,
  createNodesV2: createNodes,
  createDependencies,
};
