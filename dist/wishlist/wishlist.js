"use strict";

function fillGift(template, gift, detailView) {
  const content = template.content.cloneNode(true);
  content.querySelector(".gift-name").textContent = gift.name;
  content.querySelector(".category").textContent = gift.category;

  const image = content.querySelector(".media");
  if (gift.image) {
    image.alt = detailView ? gift.imageAlt : "";
    image.addEventListener("error", () => image.remove(), { once: true });
    image.src = gift.image;
  } else {
    image.remove();
  }
  return content;
}

function showCatalog(list) {
  const template = document.getElementById("card-template");
  const textGifts = list.querySelector(".text-gifts");
  const forms = { one: "подарок", few: "подарка", many: "подарков", other: "подарка" };
  const form = new Intl.PluralRules("ru").select(gifts.length);
  document.getElementById("count").textContent = gifts.length + " " + forms[form];

  for (const gift of gifts) {
    const card = fillGift(template, gift, false);
    const link = card.querySelector("a");
    link.href = "gift.html?id=" + encodeURIComponent(gift.id);
    link.setAttribute("aria-label", gift.name);
    const image = link.querySelector("img");
    if (image) {
      image.addEventListener("error", () => textGifts.append(link), { once: true });
      list.insertBefore(card, textGifts);
    } else {
      textGifts.append(card);
    }
  }
}

function showDetail(container) {
  const id = new URLSearchParams(location.search).get("id");
  const gift = gifts.find(item => item.id === id);
  if (!gift) {
    document.title = "Подарок не найден — A74K4";
    container.append(document.getElementById("missing-template").content.cloneNode(true));
    return;
  }

  document.title = gift.name + " — Вишлист A74K4";
  const detail = fillGift(document.getElementById("detail-template"), gift, true);
  detail.querySelector(".description").textContent = gift.description;
  const productLink = detail.querySelector(".product-link");
  const url = gift.productUrl?.trim();
  if (url && /^https?:\/\//i.test(url) && URL.canParse(url)) {
    productLink.href = url;
  } else {
    productLink.remove();
  }

  const specs = detail.querySelector(".specs");
  for (const [label, value] of gift.details) {
    const row = document.createElement("div");
    const term = document.createElement("dt");
    const definition = document.createElement("dd");
    term.textContent = label;
    definition.textContent = value;
    row.append(term, definition);
    specs.append(row);
  }
  container.append(detail);
}

const catalog = document.getElementById("gifts");
if (catalog) {
  showCatalog(catalog);
} else {
  showDetail(document.getElementById("gift"));
}
