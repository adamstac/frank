export async function encore() {
  const response = await fetch("/api/encore");
  if (!response.ok) throw new Error(`No encore: ${response.status}`);
  return response.json();
}
