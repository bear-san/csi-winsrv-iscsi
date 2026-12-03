param($Params)
if (Test-Path -LiteralPath $Params.path -PathType Leaf) {
    Remove-Item -LiteralPath $Params.path -Force | Out-Null
}
