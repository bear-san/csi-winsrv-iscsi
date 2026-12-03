param($Params)
$target = Find-CsiTarget $Params.targetName
if (-not $target) {
    Stop-CsiOperation 'NotFound' "target $($Params.targetName) not found"
}
if (-not @($target.LunMappings | Where-Object { $_ -and $_.Path -eq $Params.path })) {
    Stop-CsiOperation 'NotFound' "target $($Params.targetName) does not map $($Params.path)"
}
Remove-IscsiVirtualDiskTargetMapping -TargetName $Params.targetName -Path $Params.path | Out-Null
