const collator = new Intl.Collator('en', { numeric: true });

export function compareGPTModels(left: string, right: string): number {
  const leftVersion = /^gpt-(\d+(?:\.\d+)*)/.exec(left)?.[1] ?? '';
  const rightVersion = /^gpt-(\d+(?:\.\d+)*)/.exec(right)?.[1] ?? '';
  return collator.compare(rightVersion, leftVersion) || collator.compare(left, right);
}
