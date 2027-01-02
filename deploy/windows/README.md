# Running Magpie as a Windows Service (WinSW or NSSM)

Never store plaintext Bearer tokens in XML service descriptors or global environment variables. Store the token in `C:\ProgramData\magpie\serve.token` and restrict its ACL with `icacls`.

## 1. Prepare directories and token file (elevated PowerShell)

```powershell
$root = "C:\ProgramData\magpie"
New-Item -ItemType Directory -Force -Path "$root\bin", "$root\config", "$root\data", "$root\cache", "$root\logs" | Out-Null

# Copy magpie.exe into C:\ProgramData\magpie\bin\magpie.exe
# Generate a 32-byte hex Bearer token:
$bytes = New-Object byte[] 32
[System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
($bytes | ForEach-Object { $_.ToString("x2") }) -join "" | Set-Content -NoNewline -Encoding ASCII "$root\serve.token"

# Restrict serve.token to SYSTEM and Administrators (adjust if using a dedicated service account):
icacls "$root\serve.token" /inheritance:r /grant:r "SYSTEM:(R)" "Administrators:(F)"
```

## 2. Option A — WinSW v2/v3

1. Place `winsw.exe` next to `magpie-winsw.xml` in `C:\ProgramData\magpie\` and rename `winsw.exe` to `magpie-winsw.exe`.
2. Install and start:

```powershell
cd C:\ProgramData\magpie
.\magpie-winsw.exe install
.\magpie-winsw.exe start
.\magpie-winsw.exe status
```

3. Verify healthcheck:

```powershell
C:\ProgramData\magpie\bin\magpie.exe serve --healthcheck --addr 127.0.0.1:8080
```

4. Uninstall:

```powershell
cd C:\ProgramData\magpie
.\magpie-winsw.exe stop
.\magpie-winsw.exe uninstall
```

## 3. Option B — NSSM

```powershell
nssm install magpie "C:\ProgramData\magpie\bin\magpie.exe" `
  "serve --transport http --addr 127.0.0.1:8080 --api --metrics --log-format json --token-file C:\ProgramData\magpie\serve.token"
nssm set magpie AppDirectory "C:\ProgramData\magpie"
nssm set magpie AppStdout "C:\ProgramData\magpie\logs\stdout.log"
nssm set magpie AppStderr "C:\ProgramData\magpie\logs\stderr.log"
nssm set magpie AppEnvironmentExtra "XDG_CONFIG_HOME=C:\ProgramData\magpie\config" "XDG_DATA_HOME=C:\ProgramData\magpie\data" "XDG_CACHE_HOME=C:\ProgramData\magpie\cache" "MAGPIE_CACHE_DB=C:\ProgramData\magpie\data\cache.db"
nssm start magpie
```

To remove the NSSM service:

```powershell
nssm stop magpie
nssm remove magpie confirm
```
