import { encore, setlist, type Song } from "./songs";
import "./style.css";

const app = document.querySelector("#app")!;
const heading = document.createElement("h1");
const list = document.createElement("ol");
const button = document.createElement("button");

function add(song: Song) {
  const item = document.createElement("li");
  item.textContent = `${song.title}, ${song.year}`;
  list.append(item);
}

heading.textContent = "Tonight’s setlist";
button.textContent = "Encore";
button.addEventListener("click", async () => add(await encore()));
setlist().forEach(add);
app.append(heading, list, button);
