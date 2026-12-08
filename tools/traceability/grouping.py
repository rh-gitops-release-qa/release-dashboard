# Product area -> feature group -> feature ids. Every in-scope feature must appear exactly once.
import json, sys
G = [
 ("Install & lifecycle", "Installing the operator, getting to the default instance, removing it, and collecting diagnostics.", [
   ("Install and first access", "P001 P002 P004 P005 P006 N025 P211"),
   ("Uninstall", "P007 P008"),
   ("Supportability", "P003 P009 N026"),
   ("Other platforms", "N031 U153")]),
 ("Argo CD instances", "Creating and configuring Argo CD instances through the ArgoCD CR and operator settings.", [
   ("Instance types and scope", "P020 P023 P024 E001 E002 E012 E022"),
   ("Tenancy and permissions", "P021 P121 P122 P124 P127 P128 P129 P130"),
   ("Managing cluster configuration", "P120 P123 P125 P126 P210"),
   ("Placement and resources", "P022 P025 P070 P200 P201 N003 R014 C007 C037"),
   ("Scaling, HA and sharding", "U043 P131 N001 P132 U044 C019 C017 C018 C012 N002 N030"),
   ("Turning components on or off, remote components", "C013 C027 C030 C038 C028 C034"),
   ("Server and repo server settings", "C040 C041 C042 C039 C009 N023 C031 C032 C033 C035"),
   ("Operator settings (env vars)", "E003 E004 E005 E006 E008 E009 E011 E013 U155"),
   ("Configuration fields", "P033 C001 C003 C005 C006 C008 C010 C011 C014 C015 C020 C021 C022 C023")]),
 ("Application delivery", "Defining, syncing and observing Applications with Argo CD.", [
   ("Create and sync", "P080 P081 P083 U005 U007 U010 U051 U052"),
   ("Automated sync and sync control", "P082 U001 U002 U003 U004 U006 U036"),
   ("Sources", "P030 U012 U013 U014 U015 U016 U017 U018 R001 R002 U049"),
   ("Diffing, health and tracking", "P031 N006 U008 U009 U011 U031 U032 U033 U034 U037"),
   ("Projects and apps in any namespace", "P084 P085 P086 U022 U029 U030"),
   ("Repositories and clusters", "U019 U028 U035 U048"),
   ("UI features", "U038 U039 U040 U041 U050"),
   ("Disaster recovery and core mode", "U045 U042 C024")]),
 ("ApplicationSets", "Generating many Applications from one template.", [
   ("Generators and templates", "U053 U054 U055 U056 U057 U058 U059 U060 U061 U062 U064"),
   ("AppSets in any namespace and SCM limits", "P100 P101 P102 P103 P104"),
   ("Progressive sync and lifecycle", "P105 P106 P107 P108 P109 P110 N007 U063"),
   ("Configuration fields", "C002 C004")]),
 ("Security & access", "Who can log in, what they may do, and how traffic and secrets are protected.", [
   ("Login and SSO", "P061 P062 P063 U026 C043 N028"),
   ("Local users and admin", "P064 P065 P066 P067 P068 P069 U025"),
   ("Authorization and RBAC", "P060 U023 U024 U027"),
   ("TLS, transport and network policies", "R004 N004 E007 P180 P181 U046 U020 C029 C036 P026 N022"),
   ("Secrets and sensitive data", "P032 P182 P183 P184 R005"),
   ("Supply chain (signatures)", "U021 R006")]),
 ("Progressive delivery (Argo Rollouts)", "Canary and blue-green rollouts managed through the RolloutManager CR.", [
   ("Install and manage", "P160 P161 P170 P173 P172"),
   ("Strategies and operations", "U100 U101 P164 P165 P166 P167 U106 U107 U108 U113"),
   ("Analysis and experiments", "U102 U103 U104 U105"),
   ("Traffic routing", "P168 P169 U111 U112 U115 P171"),
   ("UI, dashboard and notifications", "P163 U156 U114 U109 U110"),
   ("RolloutManager fields", "C044 C045 C046 C047 C048 C049 C050 C051 C052")]),
 ("Argo CD Agent", "Managing many clusters through a principal on the hub and agents on spokes.", [
   ("Install and setup", "P146 P147 P148 P149 P150 P151 R011 R013 N009 N011 N012"),
   ("Managed and autonomous delivery", "P140 P141 P143 P144 P145 P152 P153 U120 U121 U122 U125 U127"),
   ("Agent security", "P142 R012 N008 N010 U126"),
   ("Operations and troubleshooting", "P154 U123 U124 U128 U129 U130 U131")]),
 ("Image Updater", "Updating application images automatically when new tags are pushed.", [
   ("Setup and scope", "P040 P041 N019 N018 R009 N024 U142"),
   ("Selecting and updating images", "P042 P043 P045 P046 R007 R008"),
   ("Write-back", "P044 R010 U140"),
   ("Registries and trust", "P047 P048 P049 N021 U141"),
   ("Webhooks and monitoring", "P050 P051 P052 P053 N020 P054")]),
 ("GitOps Promoter (Tech Preview)", "Promoting changes between environments through Git.", [
   ("Enable and upgrade", "R003 N027 C059"),
   ("Promotion flow", "C062 C063 C055 C056 C064 C065 C057 C067"),
   ("Commit status gates", "C054 C058 C060 C061 C066 C068 C069")]),
 ("Console plugin", "The GitOps pages in the OpenShift web console.", [
   ("Enable and deploy", "P071 P090 N014 U152 C053"),
   ("Application views", "P091 P087 P096 P097 N015 N016 N032 P099 N017"),
   ("Other resource views", "P092 P093 P094 P095 P098 N013")]),
 ("Observability", "Metrics, alerts, dashboards and logs.", [
   ("Metrics and alerts", "P192 P193 P194 P196 N005 U047 C016 C026"),
   ("Dashboards and logs", "P190 P191 P195")]),
 ("Notifications", "Sending notifications about Application events.", [
   ("Notifications", "P027 P028 P029 U065 C025")]),
 ("CLIs", "Command-line tools shipped with the product.", [
   ("argocd CLI", "P010 P011 P012 P013 P014 P015 P016 P017"),
   ("Other shipped CLIs", "U150 U151 U154 P162 N029 U132")]),
 ("Upgrade", "What an operator upgrade must keep working.", [
   ("General upgrade safety", "E010 E015 E016 E017"),
   ("Version-specific changes", "E018 E019 E020 E021")]),
]
if __name__ == "__main__":
    data = json.load(open(sys.argv[1]))
    ids = [f["id"] for f in data["features"] if f["pipe"] != "owned"]
    seen = {}
    for area, _, groups in G:
        for g, s in groups:
            for i in s.split():
                if i in seen: print("DUPLICATE", i, seen[i], (area, g))
                seen[i] = (area, g)
    missing = [i for i in ids if i not in seen]; extra = [i for i in seen if i not in ids]
    print("in scope", len(ids), "assigned", len(seen), "missing", missing, "unknown", extra)
    for area, _, groups in G:
        print(f"{area}: {sum(len(s.split()) for _, s in groups)} in {len(groups)} groups; largest {max(len(s.split()) for _, s in groups)}")
    out = {"areas": [{"name": a, "desc": d, "groups": [{"name": g, "ids": s.split()} for g, s in gs]} for a, d, gs in G]}
    json.dump(out, open(sys.argv[2] if len(sys.argv) > 2 else "grouping.json", "w"), indent=1)
