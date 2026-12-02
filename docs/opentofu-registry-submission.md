# OpenTofu Registry Submission Guide

Until `ezgamehost/ezghcloud` is published in the public OpenTofu Registry (`registry.opentofu.org`), consumers can install the provider immediately from our self-hosted registry at `tf.ezghcloud.com/ezgamehost/ezghcloud` (see [`registry-worker/`](../registry-worker/)).

To publish `ezgamehost/ezghcloud` to the public OpenTofu Registry (`registry.opentofu.org`), submit the two GitHub issue forms below in order.

> **Important:** Both submissions **must** be filed through the GitHub web UI issue forms (not `gh issue create` or the GitHub API), because the `opentofu/registry` automation parses the structured form fields.

## Prerequisites

1. Your GitHub account must be a member of the `ezgamehost` organization with **Public** membership visibility:
   - Open `https://github.com/orgs/ezgamehost/people`, locate your username, and change visibility from **Private** to **Public**.
2. Confirm `ezgamehost/terraform-provider-ezghcloud` is public and has at least one published non-draft release containing `*_SHA256SUMS`, `*_SHA256SUMS.sig`, `*_manifest.json`, and platform `.zip` archives.

---

## Step 1: Submit Provider Signing Key

Open the form:
<https://github.com/opentofu/registry/issues/new?template=provider_key.yml>

Copy and paste these exact values:

- **Title:** `Provider Key: ezgamehost`
- **Provider Namespace:** `ezgamehost`
- **Provider Name (Optional):** *(leave blank to register the key at the `ezgamehost` organization level, or enter `ezghcloud` to scope it to this provider only)*
- **Public Membership:** `[x] I have made my membership public`
- **Provider GPG Key:** *(exact contents of [`keys/release-signing.asc`](../keys/release-signing.asc); Key ID `C5ACE64236843174`, fingerprint `082E86B6B4C657BF928F0259C5ACE64236843174`)*

```text
-----BEGIN PGP PUBLIC KEY BLOCK-----

mQGNBGroU6gBDACWBcrSi1gJe5EJRMdNZ2dr8x/KeB/FoPemnMZcjS3eUGlffoRe
9L6eDkAX9gxRSzOphZKYE7n/EbJ+5rQo9DJaOGyPVxONe2JkBB9X57JcYT4LHu0S
tE/iN0FdjC4+6/mnHuzMiWE8kvTUDui6+YbDPqb5qtuICbSeB8w6rP8cCoTn61Xa
dRAlwZdQiqGDgBn41nnr0Vl+4prrLvpr4wuKOSQnA75ROXUUJB52qS7eJOte46m6
y4XX8OK1ikCvIWU7bF4wu804qIlA80VaXmmpTamKtwHd0AvAVOcdTVq1yXc0dyIy
Q0b68eT0wWX3FIKi86qsqBGssrEHKrMLTwsg/E5R++O2f0BaZD7RBwHI0X5NCW9V
iVUiyUjytW7rK/Uv9mIIbIOzKN+UCxWrlWhiXQX2tSBaKotJg1NN2ovEArgcP3ZF
pBKJh6z5LTD5dQFXpn46iw8FjuDlUKdPkvL9w1ORDcV/UvAKKWG0JUVCOC6IqOPp
AivBOblv8SPOq7sAEQEAAbQ2RVpHSCBDbG91ZCBUZXJyYWZvcm0gUmVsZWFzZXMg
PHJlbGVhc2VzQGV6Z2hjbG91ZC5jb20+iQHtBBMBCABXFiEECC6GtrTGV7+SjwJZ
xazmQjaEMXQFAmroU6gbFIAAAAAABAAObWFudTIsMi41KzEuMTIsMCwzAhsDBQsJ
CAcCAiICBhUKCQgLAgQWAgMBAh4HAheAAAoJEMWs5kI2hDF000AMAJD0RIHaj9u0
wnuSg+Gy1sEnmzJoutwtzvy0ELQOo8LUpJw0oPs8uNXix3dOSI2x1+3kk1HjU0Sc
5+/s9ovij6He2TYWt1myXuEynybuS6AXzezZNdgnUU5Af44DWHzwDZgRpyaa9iPu
QrUvzKuitsnBX9QZysPgPtPT6ZTJms9+Hp+EamE0L2nEzkOqjexj+shCbRJrRIwe
S5oGt4lTVhEuJJ0FM93S5mgPFKg5q5wCar7a9F9RyQkNtViFemINKLKX2l30mPoz
WbYN0szzCVUj6o8kG25NL8umRBBPCtONzwoQRgZOYQPv4zdw6dnYfZCyoHRsAgbW
QJrqm/ahCYulTWhzPiK8NYUkBrDpLnhuv9/i4iKlTw3kH17lP77euvcGIkkbcz8h
ms6cUs3ydGIEgerrc2/m77h1uq1mI/jXeJpvJ21GXP+DXObdjy+KE3CeNPdAgIiN
hsUg6UAUks6p/QzTen67lcImk1r3qjiVJuaouyZd7aFHuV2lcUjz0w==
=QEjj
-----END PGP PUBLIC KEY BLOCK-----
```

Wait for the automated validation comment and PR merge on `opentofu/registry` before moving to Step 2.

---

## Step 2: Submit Provider

Open the form:
<https://github.com/opentofu/registry/issues/new?template=provider.yml>

Copy and paste these exact values:

- **Title:** `Provider: ezgamehost/ezghcloud`
- **Provider Repository:** `ezgamehost/terraform-provider-ezghcloud`

---

## Verification after acceptance

Once both PRs are merged and the OpenTofu Registry index rebuilds:

```sh
curl -fsS https://registry.opentofu.org/v1/providers/ezgamehost/ezghcloud/versions | jq .
```

Consumers can then switch from `source = "tf.ezghcloud.com/ezgamehost/ezghcloud"` to the shorthand `source = "ezgamehost/ezghcloud"`.
