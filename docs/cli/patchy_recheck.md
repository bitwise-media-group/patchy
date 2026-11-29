## patchy recheck

Look again for the repository of a finding handed off without one

### Synopsis

Look again for the repository of a finding handed off without one.

The action writes only to the finding's spec. A controller sees the change and
moves the phase. Repeating an action that has already taken effect does nothing,
so it is safe to re-run.

Your RBAC decides whether the write is allowed. The CLI checks the 'recheck'
verb before writing, and the cluster's admission policy enforces it for every
client.

recheck applies to a finding handed off because no repository could be
identified, typically a cloud finding whose resource carries no ownership
labels. It runs the context enhancers again and, if a repository turns up,
sends the finding on to be investigated. If none does, the finding is handed
off again.

--repository names the repository yourself, as owner/name (on github.com) or
the repository's https URL. It is used instead of anything an enhancer finds,
and a Forge must cover it before the finding can be investigated.

```
patchy recheck finding <name...> [flags]
```

### Examples

```
  patchy recheck finding my-finding
  patchy recheck finding my-finding --repository acme/infra
  patchy recheck finding my-finding --repository https://ghe.example.com/acme/infra
```

### Options

```
      --dry-run[=true|false]   report what would change without writing
  -h, --help[=true|false]      help for recheck
      --repository string      the finding's repository, as owner/name or an https URL (one finding only)
  -l, --selector string        act on every finding matching this label selector
  -y, --yes[=true|false]       do not prompt when acting on more than one finding
```

### Options inherited from parent commands

```
  -A, --all-namespaces[=true|false]   work across every namespace
      --context string                kubeconfig context to use
      --kubeconfig string             path to the kubeconfig file
  -n, --namespace string              namespace to work in (default: the context's)
      --no-color[=true|false]         disable colour and styling
  -o, --output string                 output format: table, wide, json, yaml, name, or markdown (default "table")
      --request-timeout duration      timeout for a single API call (default 30s)
  -v, --verbose[=true|false]          log what the CLI is doing to stderr
```

### SEE ALSO

* [patchy](patchy.md)	 - Work with patchy security findings from the terminal

