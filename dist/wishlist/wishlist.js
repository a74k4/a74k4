"use strict";

const rubles = new Intl.NumberFormat("ru-RU", {
  style: "currency", currency: "RUB", trailingZeroDisplay: "stripIfInteger",
});

function fillGift(template, gift, detailView) {
  const content = template.content.cloneNode(true);
  content.querySelector(".gift-name").textContent = gift.name;
  content.querySelector(".category").textContent = gift.category;
  const price = content.querySelector(".gift-price");
  if (gift.priceKopecks != null) {
    price.textContent = rubles.format(gift.priceKopecks / 100);
  } else {
    price.remove();
  }

  const image = content.querySelector(".media");
  if (gift.image) {
    image.alt = detailView ? gift.name : "";
    image.addEventListener("error", () => image.remove(), { once: true });
    image.src = "/wishlist/photos/" + encodeURIComponent(gift.image);
  } else {
    image.remove();
  }
  return content;
}

function showCatalog(list, gifts, listPath) {
  const template = document.getElementById("card-template");
  const textGifts = list.querySelector(".text-gifts");
  const forms = { one: "подарок", few: "подарка", many: "подарков", other: "подарка" };
  const form = new Intl.PluralRules("ru").select(gifts.length);
  document.getElementById("count").textContent = gifts.length + " " + forms[form];

  for (const gift of gifts) {
    const card = fillGift(template, gift, false);
    const link = card.querySelector("a");
    link.href = listPath + "/gifts/" + encodeURIComponent(gift.id);
    const price = link.querySelector(".gift-price")?.textContent;
    link.setAttribute("aria-label", price ? gift.name + ", " + price : gift.name);
    const image = link.querySelector("img");
    if (image) {
      image.addEventListener("error", () => textGifts.append(link), { once: true });
      list.insertBefore(card, textGifts);
    } else {
      textGifts.append(card);
    }
  }
}

function showDetail(container, gift) {
  if (!gift) {
    document.title = "Подарок не найден — A74K4";
    container.append(document.getElementById("missing-template").content.cloneNode(true));
    return;
  }

  document.title = gift.name + " — Вишлист A74K4";
  const detail = fillGift(document.getElementById("detail-template"), gift, true);
  const description = detail.querySelector(".description");
  if (gift.description) {
    description.textContent = gift.description;
  } else {
    description.remove();
  }
  const productLink = detail.querySelector(".product-link");
  const url = gift.productUrl?.trim();
  if (url && /^https?:\/\//i.test(url) && URL.canParse(url)) {
    productLink.href = url;
  } else {
    productLink.remove();
  }

  const specs = detail.querySelector(".specs");
  for (const [label, value] of gift.details ?? []) {
    const row = document.createElement("div");
    const term = document.createElement("dt");
    const definition = document.createElement("dd");
    term.textContent = label;
    definition.textContent = value;
    row.append(term, definition);
    specs.append(row);
  }
  if (!specs.childElementCount) specs.remove();
  container.append(detail);
}

async function loadWishlist() {
  const status = document.getElementById("wishlist-status");
  try {
    const catalog = document.getElementById("gifts");
    if (!catalog) {
      showDetail(document.getElementById("gift"), JSON.parse(document.getElementById("gift-data").textContent));
      return;
    }
    status.textContent = "Загрузка…";
    const listPath = location.pathname.replace(/\/$/, "");
    const response = await fetch(listPath + "/api/gifts");
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const gifts = await response.json();
    showCatalog(catalog, gifts, listPath);
    status.textContent = gifts.length ? "" : "Вишлист пока пуст.";
  } catch {
    status.textContent = "Не удалось загрузить вишлист. Обнови страницу, чтобы попробовать снова.";
  }
}

loadWishlist();
