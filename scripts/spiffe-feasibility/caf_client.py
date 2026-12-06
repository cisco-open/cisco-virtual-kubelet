# Copyright 2026 Cisco Systems Inc.
# SPDX-License-Identifier: Apache-2.0
"""Bounded CAF lab client; no device discovery or credential persistence.

Trust the certificate and exact leaf SHA256 only after obtaining them through an
independent authenticated channel (the lab uses the pinned SSH connection).
The legacy_no_san exception replaces hostname identity with that exact pin; it
does NOT disable certificate chain or time validation. It is rejected for a
certificate containing SANs. A device admin/TLS endpoint remains trusted.

API paths/methods match Cisco ioxclient 1.18.0.0: HandleAuthError,
GetPlatformCapability, GetPltDockerRunTimeOptions, AppOrServiceAppDataGet/Put.
Upload is POST of raw bytes, not PUT or multipart. No upload is retried.
"""

import base64
import hashlib
import hmac
import http.client
import ipaddress
import json
import re
import ssl
from urllib.parse import quote, urlencode


PREFIX = "/iox/api/v2/hosting/"
MAX_RESPONSE = 2 * 1024 * 1024
MAX_APPDATA = 256 * 1024
_APP_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}\Z")
_PATH_PART = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}\Z")


class CAFError(Exception):
    """Credential-free error. An ambiguous upload must be read back, not retried."""

    def __init__(self, code, *, http_status=None, ambiguous=False):
        self.code = code
        self.http_status = http_status
        self.ambiguous = ambiguous
        super().__init__(code)


class CAFClient:
    def __init__(self, host, username, password, *, trusted_certificate_file,
                 leaf_sha256, owned_app_ids=(), port=443, legacy_no_san=False,
                 timeout=15):
        if not isinstance(host, str) or not host or any(c in host for c in "/\\?#@%[] \t\r\n"):
            raise CAFError("invalid_host")
        if ":" in host:
            try:
                ipaddress.IPv6Address(host)
            except ValueError:
                raise CAFError("invalid_host") from None
        elif not re.fullmatch(r"[A-Za-z0-9.-]{1,253}", host):
            raise CAFError("invalid_host")
        if not isinstance(port, int) or not 1 <= port <= 65535:
            raise CAFError("invalid_port")
        if not isinstance(timeout, (int, float)) or not 0 < timeout <= 60:
            raise CAFError("invalid_timeout")
        if not isinstance(leaf_sha256, str) or not re.fullmatch(r"[0-9a-fA-F]{64}", leaf_sha256):
            raise CAFError("invalid_leaf_pin")
        if not isinstance(username, str) or not username or ":" in username or any(c in username for c in "\r\n"):
            raise CAFError("invalid_username")
        if not isinstance(password, str) or not password:
            raise CAFError("invalid_password")
        ids = frozenset(owned_app_ids)
        if any(not isinstance(a, str) or not _APP_ID.fullmatch(a) or a in (".", "..") for a in ids):
            raise CAFError("invalid_owned_app_id")
        try:
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
            context.minimum_version = ssl.TLSVersion.TLSv1_2
            context.load_verify_locations(cafile=trusted_certificate_file)
            context.check_hostname = not legacy_no_san
            context.verify_mode = ssl.CERT_REQUIRED
        except (OSError, ssl.SSLError, ValueError):
            raise CAFError("invalid_trusted_certificate") from None
        self._host, self._port, self._timeout = host, port, timeout
        self._context = context
        self._pin = leaf_sha256.lower()
        self._legacy_no_san = bool(legacy_no_san)
        self._owned = ids
        self._basic = base64.b64encode((username + ":" + password).encode()).decode("ascii")
        self._token = None

    def _exchange(self, method, suffix, *, body=None, headers=None, limit=MAX_RESPONSE,
                  expected_status=None):
        # http.client does not follow redirects or consume environment proxies.
        connection = http.client.HTTPSConnection(self._host, self._port,
                                                timeout=self._timeout, context=self._context)
        dispatched = False
        mutation = method == "POST" and suffix != "tokenservice"
        try:
            # Explicitly finish trust checks before request() can emit credentials.
            connection.connect()
            certificate = connection.sock.getpeercert(binary_form=True)
            if not certificate or not hmac.compare_digest(hashlib.sha256(certificate).hexdigest(), self._pin):
                raise CAFError("tls_leaf_pin_mismatch")
            if self._legacy_no_san and connection.sock.getpeercert().get("subjectAltName"):
                raise CAFError("legacy_no_san_requires_certificate_without_san")
            dispatched = True
            connection.request(method, PREFIX + suffix, body=body, headers=headers or {})
            response = connection.getresponse()
            if 300 <= response.status < 400:
                raise CAFError("redirect_rejected", http_status=response.status, ambiguous=mutation)
            data = response.read(limit + 1)
            if len(data) > limit:
                raise CAFError("response_too_large", ambiguous=mutation)
            if not 200 <= response.status < 300:
                raise CAFError("http_error", http_status=response.status,
                               ambiguous=mutation and response.status >= 500)
            if expected_status is not None and response.status != expected_status:
                raise CAFError("unexpected_http_status", http_status=response.status,
                               ambiguous=mutation)
            return data
        except CAFError:
            raise
        except ssl.SSLCertVerificationError:
            raise CAFError("tls_certificate_verification_failed") from None
        except (OSError, ssl.SSLError, http.client.HTTPException, ValueError):
            raise CAFError("transport_error", ambiguous=mutation and dispatched) from None
        finally:
            connection.close()

    @staticmethod
    def _decode_json(data):
        try:
            result = json.loads(data)
        except (ValueError, UnicodeError):
            raise CAFError("invalid_json_response") from None
        if not isinstance(result, dict):
            raise CAFError("invalid_json_response")
        return result

    def _headers(self):
        if not self._basic:
            raise CAFError("credentials_forgotten")
        if self._token is None:
            data = self._exchange("POST", "tokenservice", headers={
                "Authorization": "Basic " + self._basic, "Accept": "application/json"})
            result = self._decode_json(data)
            token_object = result.get("token")
            token = token_object.get("id") if isinstance(token_object, dict) else None
            if not isinstance(token, str) or not token or len(token) > 16384 or any(ord(c) < 33 or ord(c) > 126 for c in token):
                raise CAFError("invalid_token_response")
            self._token = token
        return {"X-Token-Id": self._token}

    def authenticate(self):
        """Obtain a fresh token explicitly, for example after IOS CLI activation.

        The token stays in memory and is never returned. Failed authentication
        leaves no stale token available for subsequent requests.
        """
        self._token = None
        self._headers()

    def _authenticated_read(self, suffix, *, limit=MAX_RESPONSE, expected_status=None):
        # A stale token can be invalidated by platform activity. Refresh once
        # only for a read rejected with 401; no retry on auth failures, outages,
        # 403, malformed responses, or any upload. Each attempt rechecks TLS.
        for attempt in range(2):
            headers = self._headers()
            try:
                return self._exchange("GET", suffix, headers=headers, limit=limit,
                                      expected_status=expected_status)
            except CAFError as error:
                if error.code != "http_error" or error.http_status != 401:
                    raise
                self._token = None
                if attempt:
                    raise

    def capability(self):
        return self._decode_json(self._authenticated_read("platform/capability"))

    def runtime_options(self, options=None, *, quote_options=False):
        suffix = "platform/runtime_options"
        if options is not None:
            if not isinstance(options, str) or not options or len(options) > 4096 or any(c in options for c in "\r\n\x00"):
                raise CAFError("invalid_runtime_options_query")
            # ioxclient 1.18 uses strconv.Quote, but some CAF releases parse the
            # plain option string. Keep this explicit for platform qualification.
            value = json.dumps(options, ensure_ascii=True) if quote_options else options
            suffix += "?" + urlencode({"options": value})
        return self._decode_json(self._authenticated_read(suffix))

    def _appdata_path(self, app_id, relative_path):
        if app_id not in self._owned:
            raise CAFError("app_not_owned_by_experiment")
        if not isinstance(relative_path, str) or not relative_path or len(relative_path) > 256:
            raise CAFError("invalid_appdata_path")
        parts = relative_path.split("/")
        if len(parts) > 4 or any(p in (".", "..") or not _PATH_PART.fullmatch(p) for p in parts):
            raise CAFError("invalid_appdata_path")
        return "apps/" + quote(app_id, safe="") + "/appdata/" + "/".join(quote(p, safe="") for p in parts)

    def get_appdata(self, app_id, relative_path):
        suffix = self._appdata_path(app_id, relative_path)
        return self._authenticated_read(suffix, limit=MAX_APPDATA)

    def appdata_directory(self, app_id, relative_directory=""):
        """Read one owned parent directory, without inferring file absence.

        Returns bounded raw bytes from an exact HTTP 200 response. Errors,
        malformed JSON and unrecognized payloads never establish absence.
        """
        if relative_directory == "":
            if app_id not in self._owned:
                raise CAFError("app_not_owned_by_experiment")
            suffix = "apps/" + quote(app_id, safe="") + "/appdata/"
        else:
            suffix = self._appdata_path(app_id, relative_directory) + "/"
        return self._authenticated_read(suffix, limit=MAX_APPDATA, expected_status=200)

    @staticmethod
    def _directory_names(data):
        # ioxclient 1.18 AppOrServiceAppDataGet consumes a complete top-level
        # array of {name: string, type: string, size: number}. There is no
        # pagination envelope. Reject extensions/partial/unknown responses;
        # never reinterpret an appdata error (including CAF's missing-file
        # HTTP 500) as an empty directory.
        def unique_object(pairs):
            result = {}
            for key, value in pairs:
                if key in result:
                    raise ValueError("duplicate key")
                result[key] = value
            return result

        try:
            entries = json.loads(data, object_pairs_hook=unique_object)
        except (ValueError, UnicodeError):
            raise CAFError("unrecognized_appdata_directory") from None
        if not isinstance(entries, list) or len(entries) > 1024:
            raise CAFError("unrecognized_appdata_directory")
        names = set()
        for entry in entries:
            if not isinstance(entry, dict) or set(entry) != {"name", "type", "size"}:
                raise CAFError("unrecognized_appdata_directory")
            name, kind, size = entry["name"], entry["type"], entry["size"]
            if (not isinstance(name, str) or name in (".", "..")
                    or not _PATH_PART.fullmatch(name) or name in names
                    or not isinstance(kind, str) or not 1 <= len(kind) <= 64
                    or any(ord(c) < 33 or ord(c) > 126 for c in kind)
                    or type(size) not in (int, float) or not 0 <= size <= 2**63 - 1
                    or int(size) != size):
                raise CAFError("unrecognized_appdata_directory")
            # Every entry blocks replacement regardless of its reported type.
            names.add(name)
        return names

    def upload_appdata(self, app_id, relative_path, data, *, replace=False):
        """Upload one owned file. No atomic create/exclusive-write API is claimed.

        Default directory-read-before-write avoids knowingly replacing a file;
        this is not concurrency protection against another privileged CAF user.
        Callers must reserve unique fixture IDs/paths and verify readback. An
        ambiguous failure may already have written the file; do not replay.
        """
        suffix = self._appdata_path(app_id, relative_path)
        if not isinstance(data, bytes) or len(data) > MAX_APPDATA:
            raise CAFError("invalid_appdata_bytes")
        if not replace:
            parent, _, name = relative_path.rpartition("/")
            names = self._directory_names(self.appdata_directory(app_id, parent))
            if name in names:
                raise CAFError("appdata_already_exists")
        headers = self._headers()
        headers["Content-Type"] = "application/octet-stream"
        # Do not expose server bodies/Location values; the caller checks readback.
        self._exchange("POST", suffix, body=data, headers=headers)

    def forget_credentials(self):
        """Drop references; Python does not guarantee erasure of immutable strings."""
        self._token = None
        self._basic = ""
