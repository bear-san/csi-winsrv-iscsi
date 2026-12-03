param($Params)
if (Test-Path -LiteralPath $Params.path) {
    Stop-CsiOperation 'AlreadyExists' "$($Params.path) already exists"
}
$arguments = @{
    Path        = $Params.path
    SizeBytes   = [uint64]::Parse($Params.sizeBytes, [Globalization.CultureInfo]::InvariantCulture)
    Description = $Params.description
}
if ($Params.fixed) {
    $arguments['UseFixed'] = $true
}
ConvertTo-CsiVirtualDisk (New-IscsiVirtualDisk @arguments)
