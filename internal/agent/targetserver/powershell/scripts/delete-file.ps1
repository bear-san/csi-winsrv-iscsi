param($Params)
# V13: right after Remove-IscsiVirtualDisk the target service may still hold the file, which surfaces
# as access denied. Retrying for a bounded time avoids failing a delete that would succeed moments later.
$attempts = 20
for ($i = 1; $i -le $attempts; $i++) {
    if (-not (Test-Path -LiteralPath $Params.path -PathType Leaf)) {
        return
    }
    try {
        Remove-Item -LiteralPath $Params.path -Force | Out-Null
        return
    }
    catch {
        if ($i -eq $attempts) {
            throw
        }
        Start-Sleep -Milliseconds 500
    }
}
