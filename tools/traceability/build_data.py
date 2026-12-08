import csv, json, re, os, sys, collections
G = sys.argv[1]; TRI = sys.argv[2]; JS = sys.argv[3]; OUT = sys.argv[4]
REPOS = {
 'gitops-operator': ('redhat-developer/gitops-operator','ecee9d63'),
 'argo-cd': ('argoproj/argo-cd','v3.6.4'),
 'argo-rollouts-manager': ('argoproj-labs/argo-rollouts-manager','b9d5c786'),
 'argo-rollouts': ('argoproj/argo-rollouts','v1.10.2'),
 'argocd-agent': ('argoproj-labs/argocd-agent','v0.11.1'),
 'argocd-image-updater': ('argoproj-labs/argocd-image-updater','v1.5.1'),
 'gitops-promoter': ('argoproj-labs/gitops-promoter','v0.49.0'),
 'rollouts-plugin-trafficrouter-openshift': ('argoproj-labs/rollouts-plugin-trafficrouter-openshift','98c7fb9c'),
 'gitops-operator-upgrade': ('rh-gitops-release-qa/gitops-operator','59b9f92'),
 'gitops-operator-qa-latest': ('rh-gitops-release-qa/gitops-operator','konflux-integration-latest'),
 'catalog': ('rh-gitops-midstream/catalog','93f97e57'),
}
inv = list(csv.DictReader(open(f'{G}/test_inventory.csv')))
idx = {}
for t in inv:
    idx.setdefault((t['repo'], os.path.basename(t['file'])), []).append(t)
def find(repo, fname, spec, tags):
    cands = idx.get((repo, os.path.basename(fname)), [])
    sp = spec.strip()
    def it(x): return x['spec'].split(' > ')[-1].strip()
    m = [c for c in cands if c['spec'].strip()==sp or it(c)==sp or it(c).startswith(sp[:120]) or sp.startswith(it(c)[:120]) or sp in c['spec']]
    if not m: return None
    want_run = not any(k in tags for k in ('not-in-pipeline','skipped','upstream-only'))
    m.sort(key=lambda c: (c['runs_in_our_pipeline'].startswith('yes') != want_run))
    return m[0]
AGENT_SKIPS = set(json.load(open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'agent-incluster-skips.json'))))
def run_status(s, repo, path='', spec=''):
    s = s.strip()
    if repo == 'argo-rollouts': return 'runs', 'Runs in the Rollouts phase 2 (matrix said not run; corrected)'
    if repo == 'argocd-agent':
        key = os.path.basename(path) + '::' + spec.split(' > ')[-1].strip()
        if key in AGENT_SKIPS: return 'skipped', 'Skips itself when run against an installed product (ARGOCD_AGENT_IN_CLUSTER=true)'
        return 'runs', 'Runs in the downstream-CI agent pipeline (argo-agent-test), assumed in-cluster mode; corrected'
    if s.startswith('yes'): return 'runs', s
    if s.startswith('skipped'): return 'skipped', s
    return 'not-run', s
def ui(file): return 'ui-e2e' in file
matrix = list(csv.DictReader(open(f'{G}/matrix.csv')))
RANK = {'none':0,'smoke':1,'config-only':2,'behaviour':3}
features = []; corrected = 0; corrected_agent = 0; ui_only = 0
for m in matrix:
    tests = []
    for part in [p.strip() for p in m['tests'].split(' ; ') if p.strip()]:
        um = re.match(r'^UNIT (\d+) tests? in (.*)$', part)
        if um:
            for repo, fname, n in re.findall(r'([\w.-]+):([\w./-]+)\((\d+)\)', um.group(2)):
                tests.append(dict(r=repo, f=fname, l='', s=f'{n} unit test(s) in {fname}', st='config-only', run='not-run', why='Unit tests are not run by the release pipeline', lv='unit', u='', ui=False))
            continue
        mm = re.match(r'^([^:]+):(.+?)::(.*?)\s*\[([^\]]*)\]\s*$', part)
        if not mm: continue
        repo, fname, spec, tags = mm.groups()
        tagl = [x.strip() for x in tags.split(',')]
        strength = tagl[0] if tagl[0] in RANK else 'smoke'
        t = find(repo, fname, spec, tags)
        level = t['test_level'] if t else ('unit' if 'unit' in tags else '')
        if t:
            status, why = run_status(t['runs_in_our_pipeline'], repo, t['file'], t['spec']); path, line = t['file'], t['line']
        else:
            status = 'skipped' if 'skipped' in tags else ('not-run' if ('not-in-pipeline' in tags or 'upstream' in tags) else 'unknown'); why=''; path, line = fname, ''
            if repo == 'argo-rollouts': status, why = 'runs', 'Runs in the Rollouts phase 2 (corrected)'
        gh = REPOS.get(repo)
        url = f'https://github.com/{gh[0]}/blob/{gh[1]}/{path}' + (f'#L{line}' if line else '') if gh and '/' in path else ''
        tests.append(dict(r=repo, f=path, l=line, s=spec[:170], st=strength, run=status, why=why[:140], lv=level, u=url, ui=ui(path)))
    # recompute in-pipeline strength with corrections
    orig = m['strength_in_pipeline']
    best = max([RANK[t['st']] for t in tests if t['run']=='runs'] or [0])
    inv_rank = {v:k for k,v in RANK.items()}
    new = inv_rank[max(best, RANK.get(orig,0)) if orig in RANK else best]
    corr = ''
    if orig in RANK and RANK[new] > RANK[orig]:
        src = {t['r'] for t in tests if t['run'] == 'runs' and RANK[t['st']] == RANK[new]}
        why_src = 'upstream argo-rollouts e2e runs in phase 2' if 'argo-rollouts' in src else 'argocd-agent e2e runs in the downstream-CI agent pipeline'
        corr = f'Raised from {orig}: {why_src}'; corrected += 1
        if 'argocd-agent' in src: corrected_agent += 1
    # UI-only behaviour: in-pipeline behaviour comes only from UI specs
    nonui = max([RANK[t['st']] for t in tests if t['run']=='runs' and not t['ui']] or [0])
    uionly = new == 'behaviour' and nonui < 3 and any(t['ui'] and t['run']=='runs' and t['st']=='behaviour' for t in tests)
    if uionly: ui_only += 1
    tests.sort(key=lambda t: ({'runs':0,'skipped':1,'not-run':2,'unknown':3}[t['run']], -RANK[t['st']], t['lv']=='unit'))
    features.append(dict(id=m['feature_id'], name=m['feature'], comp=m['component'], doc=m['doc_source'], ver=m['product_version'],
        origin=m['origin'], sec=m['security']=='yes', any=m['strength'], pipe=new if m['origin']!='owned-elsewhere' else 'owned', pipe_orig=orig,
        corr=corr, uionly=uionly, upg=m['checked_after_upgrade'], conf=m['confidence'], notes=m['notes'][:600], cr=m['cr_fields'][:300],
        runs=m['runs_in_our_pipeline'][:200], tests=tests, n_e2e=int(m['n_tests_e2e'] or 0), n_unit=int(m['n_tests_unit'] or 0)))
# Jira per feature from triage
LABEL = {'E: sync windows':'GITOPS-12366','E: round-robin sharding distributes clusters':'GITOPS-12367','E: metrics scraped and alerts fire':'GITOPS-12368',
 'E: uninstall and reinstall':'GITOPS-12369','E: must-gather covers all instances':'GITOPS-12370','E: infra-node placement':'GITOPS-12371',
 'E: argocd core mode':'GITOPS-12372','E: shipped CLI binaries smoke test':'GITOPS-12373','E: remote Redis / repo-server':'GITOPS-12374',
 'E: MEMORY_OPTIMIZATION_ENABLED':'GITOPS-12375','E: run GitOps Promoter upstream e2e against product (TP)':'GITOPS-12376',
 'B6: repo TLS certs and SSH known hosts':'GITOPS-12361','C10: Dex connector login':'GITOPS-12362','C11: AppSets in any namespace via glob/regex':'GITOPS-12363',
 'C12: cluster-scoped permissions (default roles off, aggregated, custom)':'GITOPS-12364'}
def keys(target):
    if target in LABEL: return [LABEL[target]]
    if target.startswith('xKS release tasks'): return ['GITOPS-12195','GITOPS-12216','GITOPS-12217','GITOPS-12218']
    out = []
    for a, b in re.findall(r'GITOPS-(\d+)\.\.(\d+)', target): out += [f'GITOPS-{n}' for n in range(int(a), int(b)+1)]
    target = re.sub(r'GITOPS-\d+\.\.\d+', '', target)
    for a, b in re.findall(r'GITOPS-(\d{5})-(\d{5})', target): out += [f'GITOPS-{n}' for n in range(int(a), int(b)+1)]
    target = re.sub(r'GITOPS-\d{5}-\d{5}', '', target)
    for grp in re.findall(r'GITOPS-\d+(?:/\d+)*', target):
        out += [f'GITOPS-{n}' for n in re.findall(r'\d+', grp)]
    return out
gaps = {}
gr = {x['rank']: x for x in csv.DictReader(open(f'{G}/gaps_ranked.csv'))}
for x in csv.DictReader(open(TRI)):
    g = gr[x['rank']]
    for fid in x['feature_ids'].split(','):
        gaps.setdefault(fid.strip(), []).append(dict(rank=int(x['rank']), fids=[y.strip() for y in x['feature_ids'].split(',')], title=x['title'], bucket=x['bucket'], target=x['target'], keys=keys(x['target']), why=g['reasoning'][:700]))
allkeys = set()
for f in features:
    f['gaps'] = sorted(gaps.get(f['id'], []), key=lambda g: g['rank'])
    for g in f['gaps']: allkeys.update(g['keys'])
summ = json.load(open(JS)) if os.path.exists(JS) else {}
names = collections.defaultdict(set)
for t in inv:
    b = os.path.basename(t['file']); mm = re.match(r'^(1-\d{3})_', b)
    if mm: names[mm.group(1)].add(t['repo'] + ':' + t['file'])
    g = re.match(r'^(Test[A-Za-z0-9_]+)', t['spec'].split(' > ')[-1].strip())
    if g: names[g.group(1)].add(t['repo'] + ':' + t['file'])
amb = sorted(k for k, v in names.items() if len(v) > 1)
data = dict(features=features, jira=summ, corrected=corrected, corrected_agent=corrected_agent, ui_only=ui_only, amb=amb)
json.dump(data, open(OUT,'w'), separators=(',',':'))
print('agent raised', corrected_agent); print(len(features), 'features;', sum(len(f['tests']) for f in features), 'test refs; corrected', corrected, '; ui-only behaviour rows', ui_only, '; size', os.path.getsize(OUT))
print('unit aggregates', sum(1 for f in features for t in f['tests'] if t['lv']=='unit' and not t['l'])); print('unknown-status tests', sum(1 for f in features for t in f['tests'] if t['run']=='unknown'), '; no-url', sum(1 for f in features for t in f['tests'] if not t['u']))
print('keys', sorted(allkeys))
