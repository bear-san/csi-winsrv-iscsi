param($Params)
if (-not (Find-CsiTarget $Params.name)) {
    Stop-CsiOperation 'NotFound' "target $($Params.name) not found"
}
Remove-IscsiServerTarget -TargetName $Params.name | Out-Null
