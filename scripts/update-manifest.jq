# Input is GitHub's latest published release response.
if .draft != false or .prerelease != false or
   (.tag_name | test("^v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)$") | not)
then error("expected a stable release with a vX.Y.Z tag")
else
  .tag_name as $tag |
  .assets as $published |
  {
    schema: 1,
    tag_name: $tag,
    assets: ([
      "macOS-universal.dmg",
      "Windows-x64-setup.exe",
      "Windows-x64-portable.exe",
      "linux-amd64.deb",
      "linux-arm64.deb",
      "linux-x86_64.rpm",
      "linux-aarch64.rpm"
    ] | map(
      ("TermFerry-" + $tag + "-" + .) as $name |
      ("https://github.com/" + $repository + "/releases/download/" + $tag + "/" + $name) as $url |
      [$published[] | select(.name == $name and .state == "uploaded" and
        .browser_download_url == $url and .size > 0 and .size <= 268435456 and
        ((.digest // "") | test("^sha256:[0-9a-fA-F]{64}$")))] |
      if length == 1 then .[0] | {name, browser_download_url, digest, size}
      else error("missing or invalid published asset: " + $name)
      end
    ))
  }
end
