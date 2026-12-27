# Starts the WSL machine of a downloaded layer under the name agent-manager-ci.
param([Parameter(Mandatory)] [string] $Folder)
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $true
$env:WSL_UTF8 = '1'
$packed = (Get-ChildItem $Folder -Filter 'machine.*.zst').FullName
$machine = $packed -replace '\.zst$', ''
zstd -q -d $packed -o $machine
if ($machine.EndsWith('.vhdx')) {
  wsl --import-in-place agent-manager-ci $machine
} else {
  wsl --import agent-manager-ci "$Folder\wsl1" $machine --version 1
}
wsl --distribution agent-manager-ci --user root --exec uname -r
