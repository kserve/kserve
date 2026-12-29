(.runs[]?.results[]? | select(has("fixes"))) |= (
  .fixes |= map(select(all(
    .artifactChanges[]?.replacements[]?.insertedContent? | objects | select(has("text")) | .text;
    type == "string"
  ))) |
  if .fixes == [] then del(.fixes) else . end
)
