param($Params)
if (-not (Find-CsiTarget $Params.name)) {
    Stop-CsiOperation 'NotFound' "target $($Params.name) not found"
}
[string[]]$ids = @($Params.initiatorIds | Where-Object { $_ })
Set-IscsiServerTarget -TargetName $Params.name -InitiatorIds $ids | Out-Null
