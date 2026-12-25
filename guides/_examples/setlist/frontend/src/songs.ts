export type Song = { title: string; year: number };

export function setlist(): Song[] {
  return JSON.parse(document.querySelector("#songs")!.textContent!);
}

export async function encore(): Promise<Song> {
  const response = await fetch("/api/encore");
  if (!response.ok) throw new Error(`No encore: ${response.status}`);
  return response.json();
}
