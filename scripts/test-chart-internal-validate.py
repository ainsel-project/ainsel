#!/usr/bin/env python3
"""Render the shared internal-validation credential through a Secret.

The four consumers must all resolve the same name and key. The legacy literal
creates a chart-managed Secret; an existing Secret ref wins over it. With
neither value set, the credential and its environment entries stay disabled.
"""

import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
CHART = ROOT / "chart"
HELM = os.environ.get("HELM", "helm")
BASE = ["mcp.enabled=true"]
CONSUMERS = {
    "hub": "HUB_INTERNAL_VALIDATE_SECRET",
    "agent-operator": "HUB_INTERNAL_VALIDATE_SECRET",
    "event-gateway-operator": "HUB_INTERNAL_VALIDATE_SECRET",
    "ainsel-mcp": "INTERNAL_VALIDATE_SECRET",
}


def render(value_sets, string_values=False):
    command = [HELM, "template", "ainsel", str(CHART)]
    option = "--set-string" if string_values else "--set"
    for value_set in value_sets:
        command += [option, value_set]
    result = subprocess.run(command, capture_output=True, text=True)
    if result.returncode != 0:
        sys.exit(f"helm template failed for {value_sets}:\n{result.stderr}")
    return result.stdout


def documents(manifests):
    return re.split(r"(?m)^---$", manifests)


def doc_named(manifests, kind, name):
    for document in documents(manifests):
        if re.search(rf"(?m)^kind: {kind}$", document) and re.search(
            rf"(?m)^  name: {re.escape(name)}$", document
        ):
            return document
    return ""


def env_block(manifest, env_name):
    match = re.search(
        rf"(?ms)^            - name: {re.escape(env_name)}\n"
        r"(.*?)(?=^            - name: |\Z)",
        manifest,
    )
    return match.group(1) if match else ""


def check_render(manifests, secret_name, secret_key, expect_secret):
    for deployment_name, env_name in CONSUMERS.items():
        deployment = doc_named(manifests, "Deployment", deployment_name)
        assert deployment, f"missing Deployment {deployment_name}"
        block = env_block(deployment, env_name)
        if secret_name is None:
            assert not block, f"{deployment_name} should not receive {env_name}"
            continue
        assert "valueFrom:" in block, f"{deployment_name} lost secretKeyRef"
        assert "secretKeyRef:" in block, f"{deployment_name} lost secretKeyRef"
        assert re.search(
            rf"(?m)^                  name: {re.escape(json.dumps(secret_name))}$", block
        ), f"{deployment_name} has the wrong Secret name"
        assert re.search(
            rf"(?m)^                  key: {re.escape(json.dumps(secret_key))}$", block
        ), f"{deployment_name} has the wrong Secret key"
        assert not re.search(r"(?m)^              value:", block), (
            f"{deployment_name} still has a literal {env_name} value"
        )

    secret = doc_named(manifests, "Secret", "ainsel-internal-validate")
    if expect_secret:
        assert secret, "literal-only configuration must create the chart Secret"
        assert "helm.sh/resource-policy: keep" in secret, (
            "chart-managed Secret must survive a switch to a ref"
        )
        assert re.search(r'(?m)^  secret: "my-secret"$', secret), (
            "chart-managed Secret must contain the legacy literal"
        )
    else:
        assert not secret, "an existing Secret ref must suppress the chart Secret"


def check_partial_ref(value_set, missing_field):
    command = [HELM, "template", "ainsel", str(CHART), "--set", value_set]
    result = subprocess.run(command, capture_output=True, text=True)
    assert result.returncode != 0, f"partial ref unexpectedly rendered: {value_set}"
    assert missing_field in result.stderr, (
        f"partial ref did not explain the missing {missing_field}: {result.stderr}"
    )


def main():
    literal = render(BASE + ["auth.internalValidateSecret=my-secret"])
    check_render(literal, "ainsel-internal-validate", "secret", True)

    ref = render(BASE + [
        "auth.internalValidateSecretRef.name=existing",
        "auth.internalValidateSecretRef.key=token",
    ])
    check_render(ref, "existing", "token", False)

    both = render(BASE + [
        "auth.internalValidateSecret=my-secret",
        "auth.internalValidateSecretRef.name=existing",
        "auth.internalValidateSecretRef.key=token",
    ])
    check_render(both, "existing", "token", False)

    # Reserved YAML scalars must remain strings in secretKeyRef.
    reserved = render(BASE + [
        "auth.internalValidateSecretRef.name=null",
        "auth.internalValidateSecretRef.key=true",
    ], string_values=True)
    check_render(reserved, "null", "true", False)

    # Migrating to a ref with the managed Secret's name must not render a
    # replacement Secret; the annotated Secret from the prior release is kept.
    migration = render(BASE + [
        "auth.internalValidateSecret=my-secret",
        "auth.internalValidateSecretRef.name=ainsel-internal-validate",
        "auth.internalValidateSecretRef.key=secret",
    ])
    check_render(migration, "ainsel-internal-validate", "secret", False)

    neither = render(BASE)
    check_render(neither, None, None, False)

    check_partial_ref("auth.internalValidateSecretRef.name=existing", "key")
    check_partial_ref("auth.internalValidateSecretRef.key=token", "name")

    notes = (CHART / "templates" / "NOTES.txt").read_text()
    assert "if .Values.auth.internalValidateSecret" in notes
    assert "auth.internalValidateSecretRef` takes precedence" in notes

    print("ok: internal validation uses one Secret ref in all four Deployments")
    return 0


if __name__ == "__main__":
    sys.exit(main())
