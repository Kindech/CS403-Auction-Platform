import { useEffect, useState, type FormEvent } from "react";
import { api, ApiError } from "../lib/api";
import { itemImages, type Item } from "../types";
import { ItemCard } from "../components/ItemCard";
import { ImageUploader } from "../components/ImageUploader";

function toLocalInputValue(d: Date): string {
  const pad = (n: number) => n.toString().padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

const inputCls =
  "mt-1 w-full rounded-md bg-cream border border-slate-200 px-3.5 py-2.5 text-sm focus:outline-none focus:ring-2 focus:ring-gold/40";

export function SellerTools() {
  const [items, setItems] = useState<Item[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [uploading, setUploading] = useState(false);

  const now = new Date();
  const inFiveMin = new Date(now.getTime() + 5 * 60 * 1000);
  const inTwentyMin = new Date(now.getTime() + 20 * 60 * 1000);

  const emptyForm = () => ({
    title: "",
    description: "",
    image_urls: [] as string[],
    starting_price: 100,
    bid_increment: 10,
    start_time: toLocalInputValue(inFiveMin),
    end_time: toLocalInputValue(inTwentyMin),
  });
  const [form, setForm] = useState(emptyForm);
  // id of the item being edited; null = the form lists a new item
  const [editingId, setEditingId] = useState<string | null>(null);
  const [listError, setListError] = useState<string | null>(null);

  function startEdit(item: Item) {
    setError(null);
    setEditingId(item.id);
    setForm({
      title: item.title,
      description: item.description,
      image_urls: itemImages(item),
      starting_price: item.starting_price,
      bid_increment: item.bid_increment,
      start_time: toLocalInputValue(new Date(item.start_time)),
      end_time: toLocalInputValue(new Date(item.end_time)),
    });
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  function cancelEdit() {
    setEditingId(null);
    setError(null);
    setForm(emptyForm());
  }

  async function onDelete(item: Item) {
    if (!window.confirm(`ลบ "${item.title}" ?\nลบแล้วกู้คืนไม่ได้`)) return;
    setListError(null);
    try {
      await api.del(`/items/${item.id}`);
      if (editingId === item.id) cancelEdit();
    } catch (err) {
      setListError(
        err instanceof ApiError && err.status === 409
          ? err.message.includes("ended")
            ? `ลบ "${item.title}" ไม่ได้ เพราะการประมูลปิดแล้ว`
            : `ลบ "${item.title}" ไม่ได้ เพราะมีผู้เสนอราคาแล้ว`
          : err instanceof ApiError
            ? err.message
            : "ลบสินค้าไม่สำเร็จ",
      );
    }
    await loadItems();
  }

  async function loadItems() {
    try {
      setItems((await api.get<Item[]>("/items/mine")) ?? []);
    } catch {
      setError("ไม่สามารถโหลดรายการสินค้าของคุณได้");
    }
  }

  useEffect(() => {
    loadItems();
  }, []);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    const body = {
      ...form,
      starting_price: Number(form.starting_price),
      bid_increment: Number(form.bid_increment),
      start_time: new Date(form.start_time).toISOString(),
      end_time: new Date(form.end_time).toISOString(),
    };
    try {
      if (editingId) {
        await api.put(`/items/${editingId}`, body);
        cancelEdit();
      } else {
        await api.post("/items", body);
        setForm((f) => ({ ...f, title: "", description: "", image_urls: [] }));
      }
      await loadItems();
    } catch (err) {
      if (editingId && err instanceof ApiError && err.status === 409) {
        setError("การประมูลเริ่มแล้ว จึงแก้ไขสินค้านี้ไม่ได้");
        await loadItems();
      } else {
        setError(err instanceof ApiError ? err.message : editingId ? "แก้ไขสินค้าไม่สำเร็จ" : "ไม่สามารถลงรายการสินค้าได้");
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <div>
      <p className="text-[10px] tracking-[0.2em] text-gold-dark uppercase mb-1">สำหรับผู้ขาย</p>
      <h1 className="font-serif-display text-2xl font-bold text-ink mb-6">เครื่องมือจัดการสินค้า</h1>

      <div className="grid grid-cols-1 lg:grid-cols-2 gap-8">
        <form
          onSubmit={onSubmit}
          className="flex flex-col gap-3 rounded-xl border border-slate-100 bg-white shadow-card p-6"
        >
          <h2 className="font-serif-display text-lg font-semibold text-ink mb-1">
            {editingId ? "แก้ไขสินค้า" : "ลงรายการสินค้าใหม่"}
          </h2>
          {editingId && (
            <p className="text-xs text-ink-muted -mt-1">แก้ไขได้จนถึงเวลาเริ่มประมูลเท่านั้น</p>
          )}
          <input
            className={inputCls}
            placeholder="ชื่อสินค้า"
            value={form.title}
            onChange={(e) => setForm({ ...form, title: e.target.value })}
            required
          />
          <textarea
            className={inputCls}
            placeholder="รายละเอียดสินค้า"
            value={form.description}
            onChange={(e) => setForm({ ...form, description: e.target.value })}
          />
          <ImageUploader
            urls={form.image_urls}
            onChange={(image_urls) => setForm((f) => ({ ...f, image_urls }))}
            onBusyChange={setUploading}
          />
          <div className="grid grid-cols-2 gap-3">
            <label className="text-xs uppercase tracking-wider text-ink-muted">
              ราคาเริ่มต้น
              <input
                type="number"
                className={inputCls}
                value={form.starting_price}
                min={1}
                onChange={(e) => setForm({ ...form, starting_price: Number(e.target.value) })}
                required
              />
            </label>
            <label className="text-xs uppercase tracking-wider text-ink-muted">
              หน่วยเพิ่มราคาขั้นต่ำ
              <input
                type="number"
                className={inputCls}
                value={form.bid_increment}
                min={1}
                onChange={(e) => setForm({ ...form, bid_increment: Number(e.target.value) })}
                required
              />
            </label>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <label className="text-xs uppercase tracking-wider text-ink-muted">
              เวลาเริ่มประมูล
              <input
                type="datetime-local"
                className={inputCls}
                value={form.start_time}
                onChange={(e) => setForm({ ...form, start_time: e.target.value })}
                required
              />
            </label>
            <label className="text-xs uppercase tracking-wider text-ink-muted">
              เวลาสิ้นสุดประมูล
              <input
                type="datetime-local"
                className={inputCls}
                value={form.end_time}
                onChange={(e) => setForm({ ...form, end_time: e.target.value })}
                required
              />
            </label>
          </div>
          {error && <p className="text-red-600 text-sm">{error}</p>}
          <button
            disabled={busy || uploading}
            className="rounded-full bg-gold text-ink hover:bg-gold-dark disabled:opacity-50 px-4 py-2.5 font-semibold text-sm mt-2 transition-colors"
          >
            {busy
              ? editingId
                ? "กำลังบันทึก..."
                : "กำลังลงรายการ..."
              : uploading
                ? "รอรูปอัปโหลดให้เสร็จ..."
                : editingId
                  ? "บันทึกการแก้ไข"
                  : "ลงประมูลสินค้า"}
          </button>
          {editingId && (
            <button
              type="button"
              onClick={cancelEdit}
              className="rounded-full border border-slate-200 text-ink-muted hover:text-ink px-4 py-2 text-sm transition-colors"
            >
              ยกเลิกการแก้ไข
            </button>
          )}
        </form>

        <div>
          <h2 className="font-serif-display text-lg font-semibold text-ink mb-3">สินค้าของฉัน</h2>
          {listError && <p className="text-red-600 text-sm mb-3">{listError}</p>}
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
            {items.map((item) => (
              <div key={item.id} className={editingId === item.id ? "rounded-xl ring-2 ring-gold" : undefined}>
                <ItemCard item={item} />
                <div className="flex gap-2 mt-2">
                  {item.status === "upcoming" && (
                    <button
                      type="button"
                      onClick={() => startEdit(item)}
                      className="flex-1 rounded-full border border-slate-200 bg-white hover:border-gold px-3 py-1.5 text-xs font-semibold text-ink transition-colors"
                    >
                      แก้ไข
                    </button>
                  )}
                  {item.status !== "ended" && (
                    <button
                      type="button"
                      onClick={() => onDelete(item)}
                      className="flex-1 rounded-full border border-red-200 bg-white hover:bg-red-50 px-3 py-1.5 text-xs font-semibold text-red-700 transition-colors"
                    >
                      ลบ
                    </button>
                  )}
                </div>
              </div>
            ))}
            {items.length === 0 && <p className="text-ink-muted">คุณยังไม่ได้ลงรายการสินค้าใดๆ</p>}
          </div>
        </div>
      </div>
    </div>
  );
}
