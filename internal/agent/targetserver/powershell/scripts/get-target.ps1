param($Params)
$target = Find-CsiTarget $Params.name
if (-not $target) {
    Stop-CsiOperation 'NotFound' "target $($Params.name) not found"
}
ConvertTo-CsiTarget $target
