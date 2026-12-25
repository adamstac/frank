import { encore } from "./encore.js";

document.querySelector("button").addEventListener("click", async () => {
  const song = await encore();
  const item = document.createElement("li");
  item.textContent = `${song.title}, ${song.year}`;
  document.querySelector("ol").append(item);
});
