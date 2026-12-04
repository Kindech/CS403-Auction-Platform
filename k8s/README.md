# รันบน Kubernetes (local)

ระบบชุดเดียวกับ `deploy/docker-compose.yml` แต่รันบน Kubernetes โดย **api-server เป็น Deployment
ที่ HorizontalPodAutoscaler (HPA) เพิ่ม/ลดจำนวน pod เองตาม CPU** (2–6 pod) แทน api-1/api-2 ที่ตายตัว
ทดสอบกับ Kubernetes ของ Docker Desktop (kubeadm, single node)

| ไฟล์ | สิ่งที่สร้าง |
|---|---|
| `postgres.yaml`, `redis.yaml`, `kafka.yaml` | StatefulSet + PersistentVolumeClaim + Service (Kafka 3 broker KRaft + headless Service, และ Job `kafka-init` สร้าง topic 6 partition × 3 replica) |
| `seaweedfs.yaml` + `seaweedfs-s3.json` | StatefulSet + PVC 2Gi + Service `seaweedfs:8333` เก็บรูปสินค้า (S3 API) ที่ api-server ทุก pod ใช้ร่วมกัน nginx เสิร์ฟที่ `/images/` (ดู README หลัก หัวข้อ "รูปสินค้า") |
| `api-server.yaml` | Deployment + Service + **HPA** (min 2, max 6, เป้า CPU 50%) |
| `bid-worker.yaml` | Deployment 1 pod เสมอ (`strategy: Recreate` — ห้ามมี worker สองตัวพร้อมกัน) |
| `frontend.yaml` + `nginx.conf` | nginx เสิร์ฟหน้าเว็บและ proxy ไป Service `api-server` เปิดเป็น LoadBalancer ที่ `localhost:8080` |
| `config.yaml` | ConfigMap/Secret ของ backend (ค่า dev เหมือน compose — ห้ามใช้กับเครื่องที่เปิดสู่ภายนอก) |
| `monitoring.yaml` + `monitoring/` | Prometheus (`localhost:9090`) และ Grafana (`localhost:3000`) พร้อม dashboard |
| `run-k6.ps1` | รัน k6 script เป็น Job **ภายใน cluster** และส่ง metric เข้า Prometheus |

## ต่างจาก compose ตรงไหน

- **ไม่มีรายชื่อ api-server ที่ไหนเลย** — nginx ส่งไปที่ Service `api-server` ซึ่งกระจายไปทุก pod ที่ ready
  และ pod ใหม่ได้ event เองผ่าน Redis Pub/Sub (`auction:events`)
- **pod ตายแล้วถูกสร้างใหม่อัตโนมัติ** (self-healing) readiness probe ทุก 2 วินาที ทำให้ pod ที่ตาย
  ออกจาก Service ภายใน ~2 วินาที
- **งบ connection ของ Postgres:** ทุก pod มี connection pool ของตัวเอง ผลรวมต้องไม่เกิน
  `max_connections` (100) จึงตั้ง `POSTGRES_MAX_CONNS=10` ให้ api-server: ที่ 6 pod = 60 + bid-worker 20 = 80
  (ดูหัวข้อผลทดสอบว่าทำไม)
- ทุก pod ตั้ง `enableServiceLinks: false` — ไม่งั้น Kubernetes จะใส่ env อย่าง `KAFKA_PORT` ให้ ซึ่ง image
  ของ Kafka จะเอาไปเป็น config ของ broker แล้วพัง
- `initContainers` รอ postgres/redis/kafka พร้อมก่อน (แทน `depends_on` ของ compose)

## Scale อะไรบ้าง

**scale อัตโนมัติจริงมีแค่ api-server** ส่วนอื่นเป็นจำนวนตายตัว

| Component | จำนวน pod | Scale |
|---|---|---|
| **api-server** | **2–6** ตาม CPU | ✅ HPA เพิ่ม/ลดเอง |
| bid-worker | 1 (ทั้งระบบ ไม่ใช่ต่อสินค้า) | ❌ ตั้งใจให้มีตัวเดียว |
| frontend (nginx) | 1 | ❌ ไม่มี state เพิ่ม replicas ได้ แต่ยังไม่จำเป็น |
| Kafka | **3** broker (KRaft) | ❌ จำนวนตายตัว — broker ตาย 1 ตัว อีก 2 ตัวรับช่วง partition ต่อทันที (TC-16) |
| Postgres / Redis | 1 | ❌ replica บนเครื่องเดียวไม่ช่วย (ดูด้านล่าง) |

**ทำไม Kafka 3 ตัวแต่ Redis ตัวเดียว:** ทุก pod อยู่บน node เดียว (Docker Desktop) ถ้าเครื่องดับ replica ก็ดับด้วย
replica จึงช่วยได้แค่ตอน process ตาย Redis เปิดใหม่ในไม่ถึง 1 วินาทีและ AOF ไม่เสียบิด (TC-15) Sentinel ที่ต้อง
ตรวจพบแล้วสลับ master ไม่ได้เร็วกว่านั้น ส่วน Kafka เป็น JVM ที่เปิดใหม่ช้า (TC-10 ~7.7 วินาที) follower ที่มีข้อมูล
ครบอยู่แล้วรับช่วงได้ใน ~1.5 วินาที จึงคุ้ม ใช้ KRaft (ไม่มี ZooKeeper ซึ่ง deprecate ใน Kafka 3.5 และถูกถอดใน 4.0)
บนเครื่องเดียวระบบรับประกันว่าข้อมูลไม่หาย แต่ถ้าเครื่องดับบริการจะหยุดจนเครื่องกลับมา HA จริงต้องใช้หลาย node
รายละเอียดใน [README หลัก](../README.md#kafka-กลับมาเร็วหลัง-restart-และ-3-broker-บน-kubernetes)

**ทำไม scale api-server:** เป็นส่วนที่ภาระโตตามจำนวนคนโดยตรง — ถือ WebSocket ของผู้ชมทุกคน, รับ REST ทั้งหมด
และส่งราคาใหม่ไปหาผู้ชมทุกคน (คนดู 10,000 คน = หนึ่งบิดต้องส่ง 10,000 ข้อความ) ช่วงที่คนแห่บิดตอนใกล้ปิด
(bid sniping) ส่วนนี้หนักก่อนส่วนอื่น

**ทำไม bid-worker มีตัวเดียว:** pod เดียวอ่านครบทั้ง 6 partition และตัดสินบิดของทุกสินค้าทีละบิด ถ้ามีสองตัว
ตัดสินสินค้าเดียวกันพร้อมกัน ทั้งคู่อาจเห็นราคาเก่าแล้วรับบิดทั้งสองอัน การตัดสินแต่ละบิดเป็นแค่คำสั่ง Redis
ไม่กี่ตัว (การเขียน Postgres ทำแบบ batch แยก) ตัวเดียวจึงไม่เป็นคอขวด (TC-01 500 VU ผ่าน) — แนวทางถ้าต้อง
scale อยู่ในหัวข้อข้อจำกัด

### api-server มีกี่ตัว

ไม่ตายตัว อยู่ระหว่าง `minReplicas: 2` ถึง `maxReplicas: 6` (ใน `api-server.yaml`)

| สถานการณ์ | จำนวน api-server |
|---|---|
| ว่าง / คนน้อย (CPU เฉลี่ยต่ำกว่า 50% ของ request 100m) | **2** |
| CPU เฉลี่ยเกิน 50% | เพิ่มได้ครั้งละ 2 pod ทุก 15 วินาที |
| โหลดหนักมาก | **6** (เพดาน) |
| โหลดลดลง | รอ 60 วินาทีให้แน่ใจ แล้วลดทีละ 1 pod ต่อ 30 วินาที จนเหลือ 2 |

**ทำไมขั้นต่ำ 2 ไม่ใช่ 1:** ถ้าตัวหนึ่งตาย อีกตัวยังรับงานต่อระหว่างที่ Kubernetes สร้างตัวใหม่ (TC-09)
และ HPA ใช้เวลาหลายวินาทีกว่าจะเพิ่ม pod (วัด CPU ทุก ~15 วินาที + pod ใหม่ต้อง start/ready) จึงต้องมี
2 ตัวรับโหลดช่วงแรกไว้ก่อน

**เพิ่มเพดานเกิน 6:** ต้องลด `POSTGRES_MAX_CONNS` ลงด้วย ไม่งั้นชนเพดาน connection ของ Postgres
(ดูหัวข้อผลทดสอบ)

### `POSTGRES_MAX_CONNS` ไม่ใช่จำนวน user ต่อ pod

ค่านี้คือจำนวน connection **จาก api-server ไปหา Postgres** ไม่ใช่จำนวน user ที่ต่อเข้ามา

```
user หลายร้อยคน ──(HTTP / WebSocket)──► api-server pod ──(pool 10 เส้น)──► Postgres
```

| | user → api-server | api-server → Postgres |
|---|---|---|
| จำนวน | ไม่มีเพดานในโค้ด ขึ้นกับ CPU/RAM ของ pod | สูงสุด `POSTGRES_MAX_CONNS` (K8s 10, compose 20) |
| ถือนานแค่ไหน | WebSocket ค้างตลอดที่เปิดหน้าเว็บ | ยืมแค่ช่วง query (ไม่กี่ ms) แล้วคืน |

connection เส้นเดียวจึงรับได้หลายร้อย request ต่อวินาที และผู้ชมที่เปิดหน้าประมูลค้างไว้ไม่ใช้ Postgres เลย
(ราคาใหม่มาทาง Redis Pub/Sub, การบิดผ่าน Kafka ไปให้ bid-worker เขียน DB) ตัวเลขจริง: HPA load test
357,050 request บน 6 pod (pool 10) ไม่ fail เลย, TC-08/09 ถือ WebSocket 100–150 เส้นโดยไม่ใช้ connection
DB เพิ่ม สิ่งที่จำกัดจำนวน user ต่อ pod จริง ๆ คือ CPU (request 100m, limit 500m) และ RAM (limit 256Mi)
— ยังไม่ได้วัดว่า 1 pod รับ WebSocket ได้สูงสุดกี่เส้น

### Kubernetes ช่วยเรื่องโหลดได้แค่ไหน

- **ไม่มี K8s (compose):** api-server 2 ตัวตายตัว คนเข้ามาเยอะแค่ไหนก็มีแค่ 2 ตัวรับ
- **มี K8s:** HPA เพิ่ม pod เมื่อ CPU เกินเป้า และลดกลับเมื่อว่าง + pod ตายแล้วสร้างใหม่เอง (ทุก component
  ไม่ใช่แค่ api-server) + nginx ไม่ต้องรู้รายชื่อ server + rolling update ได้โดยไม่หยุดระบบ

ข้อแม้ที่ควรรู้:
1. **ทุก pod อยู่บนเครื่องเดียว** — เพิ่ม pod ไม่ได้เพิ่ม CPU จริง (แบ่ง CPU ก้อนเดิม) ช่วยได้แค่ใช้หลาย core
   ได้เต็มขึ้น ความจุที่เพิ่มขึ้นจริงต้องมีหลาย node (เช่นบน cloud พร้อม cluster autoscaler) สิ่งที่การทดลองนี้
   พิสูจน์คือ **กลไก scale ทำงานถูกต้อง** — pod เพิ่ม/ลดตามโหลด, pod ใหม่ได้ event ครบ, ไม่มี request fail
2. **HPA ไม่ได้ scale ทันที** — ช่วงโหลดพุ่งกะทันหัน pod ที่มีอยู่ต้องรับไปก่อน
3. **มีเพดาน** — เกิน 6 pod ก็กลับไปหนักเหมือนเดิม
4. **scale ส่วนหนึ่ง ภาระไปตกที่ส่วนอื่น** — เจอจริงตอนเพิ่มเป็น 6 pod แล้ว Postgres connection ไม่พอ
   ส่วนที่ไม่ได้ scale (Postgres, Redis, Kafka, bid-worker) ยังเป็นเพดานของทั้งระบบ

**ทดสอบเอง:** ดูจำนวน api-server ตอนนี้ (ตอนว่างจะเป็น `cpu: 1%/50%` และ `REPLICAS 2`):
```bash
kubectl -n auction get hpa
```
ดูจำนวนเปลี่ยนแบบสด — เปิดคำสั่งนี้ค้างไว้ แล้วยิงโหลดตามหัวข้อ "ดู HPA ทำงาน" ด้านล่างในอีกหน้าต่าง:
```bash
kubectl -n auction get hpa,pods -w
```
ดูว่า connection ไป Postgres ไม่เพิ่มตามจำนวนผู้ชม (นับ connection ตอนว่าง แล้วนับใหม่ระหว่างเปิดหน้าประมูล
หลายแท็บ — ตัวเลขแทบไม่เปลี่ยน):
```bash
kubectl -n auction exec postgres-0 -- psql -U auction -d auction -c "SELECT count(*) FROM pg_stat_activity WHERE datname='auction'"
```

## วิธีรัน

### แบบคำสั่งเดียว: `k8s/setup.ps1`

ทำขั้น 2–6 ด้านล่างให้ทั้งหมดในคำสั่งเดียว เหมาะกับเครื่องที่เพิ่งได้มา เช่นคอมที่มหาวิทยาลัย สคริปต์จะทำตามลำดับนี้:
1. เช็คเครื่อง: RAM, virtualization, พื้นที่ disk และเครื่องมือที่ต้องใช้
2. เปิด Docker Desktop ถ้ายังไม่เปิด แล้วรอจน Kubernetes พร้อม
3. หยุด compose
4. build image ที่ยังไม่มี
5. ติดตั้ง metrics-server ถ้ายังไม่มี (patch แค่ครั้งเดียว)
6. `kubectl apply -k k8s` แล้วรอจนทุก pod พร้อม ตรวจว่า topic `bid-requests` มี 6 partition และ bid-worker
   ได้รับครบทั้ง 6 (ถ้าไม่ครบใน 60 วินาที จะ restart bid-worker ให้หนึ่งรอบ แล้วรออีก 90 วินาที)
7. smoke test: เปิดหน้าเว็บ แล้ว login ด้วย seller@example.com
8. พิมพ์ URL และบัญชีทดสอบ

รันซ้ำได้ ขั้นไหนเสร็จแล้วจะข้ามไป
```powershell
powershell -ExecutionPolicy Bypass -File k8s\setup.ps1
```
ตัวเลือกเพิ่มเติม:
- `-Install` ติดตั้ง Docker Desktop, Git และ Node.js ผ่าน winget พร้อม WSL2 (ต้องเปิด PowerShell แบบ Run as administrator และรีบูตตามที่สคริปต์บอก)
- `-ImagesTar E:\auction-images.tar` โหลด image จากไฟล์แทนการ build หรือ pull
- `-Rebuild` build image ใหม่หลังแก้โค้ด แล้ว restart api-server, bid-worker และ frontend ให้ใช้ image ใหม่ (tag `:dev` เหมือนเดิม pod จึงไม่เปลี่ยนเอง)
- `-Reset` ลบ namespace `auction` ทิ้งพร้อม**ข้อมูลทั้งหมด** แล้ว deploy ใหม่
- `-NoOpen` ไม่ต้องเปิด browser ตอนจบ

สคริปต์ทำ**แทนกันไม่ได้**ข้อเดียว คือการเปิด Kubernetes ใน Docker Desktop (ขั้น 1) ถ้ายังไม่ได้เปิด
สคริปต์จะหยุดแล้วบอกว่าต้องกดตรงไหน

ทำไฟล์ image ไว้ใส่ USB สำหรับเครื่องที่เน็ตช้า โดยรันบนเครื่องที่ setup เสร็จแล้ว (ไฟล์ประมาณ 2–3 GB):
```powershell
powershell -ExecutionPolicy Bypass -File k8s\save-images.ps1 -Out E:\auction-images.tar
```

**ทดสอบว่าสคริปต์ใช้ได้:**
- รันคำสั่งแรกด้านบน บรรทัดสุดท้ายต้องเป็น `READY in N min`
- ทุกขั้นต้องขึ้น `OK` สีเขียว ถ้าขึ้น `XX` สีแดง จะมีบรรทัด `Fix:` บอกวิธีแก้อยู่ใต้มัน
- รันซ้ำอีกรอบ ต้องขึ้น `already built` และจบภายในไม่กี่นาที
- ตรวจด้วย `kubectl -n auction get pods,hpa` ทุก pod ต้อง Running, kafka-init ต้อง Completed และ HPA ต้องขึ้นตัวเลข CPU ไม่ใช่ `<unknown>`

### แบบทีละขั้น

**1. เปิด Kubernetes:** Docker Desktop → Settings → Kubernetes → Enable Kubernetes (เลือก **kubeadm**)
→ Apply & restart แล้วรอจนขึ้น Kubernetes running

**2. หยุด compose ก่อน** (ใช้ port 8080 เหมือนกัน และจะได้ไม่กิน RAM ซ้อน — ข้อมูลใน compose ไม่หาย):
```bash
docker compose -f deploy/docker-compose.yml stop
```

**3. Build image** (จาก root ของ repo — Kubernetes ของ Docker Desktop ใช้ image ในเครื่องได้เลย ไม่ต้อง push):
```bash
docker build -f deploy/Dockerfile.api -t auction-api:dev .
```
```bash
docker build -f deploy/Dockerfile.worker -t auction-worker:dev .
```
```bash
docker build -f deploy/Dockerfile.frontend -t auction-frontend:dev .
```

**4. ติดตั้ง metrics-server** (ครั้งแรกครั้งเดียว — HPA ต้องใช้วัด CPU; Docker Desktop ต้องเพิ่ม
`--kubelet-insecure-tls`):
```bash
kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.7.2/components.yaml
```
```bash
kubectl -n kube-system patch deployment metrics-server --type=json --patch-file k8s/metrics-server-patch.json
```

**5. Deploy:**
```bash
kubectl apply -k k8s
```
รอประมาณ 1 นาที แล้วดูสถานะ:
```bash
kubectl -n auction get pods,hpa
```
ทุก pod ต้อง `Running` (ยกเว้น `kafka-init` เป็น `Completed`) และ HPA แสดง `cpu: 1%/50%` (ถ้าเป็น
`<unknown>` ให้รอ metrics-server อีกสักครู่) จากนั้นเปิด **http://localhost:8080** — บัญชี demo เหมือน
compose (`seller@example.com` / `bidder@example.com`, รหัส `password123`) แต่เป็น database ใหม่แยกจาก
compose

Grafana อยู่ที่ **http://localhost:3000** (`admin` / `admin`) และ Prometheus ที่ **http://localhost:9090**
(port เดียวกับ compose — จึงรันพร้อม compose ไม่ได้ เหมือน 8080)

**หลังแก้โค้ด:** build image ใหม่ (ข้อ 3) แล้ว
```bash
kubectl -n auction rollout restart deploy/api-server deploy/bid-worker deploy/frontend
```

**ถ้าเคย deploy ตอน Kafka ยังเป็น broker เดียว:** StatefulSet เดิมเปลี่ยนเป็น 3 broker ทับไม่ได้ และ topic เดิมมี
replica เดียว ให้ลบของเดิม (บิดที่ยังไม่ถูกตัดสินในคิวจะหาย ส่วน Postgres/Redis ไม่กระทบ) แล้ว apply ใหม่และ restart
backend:
```bash
kubectl -n auction delete statefulset kafka
```
```bash
kubectl -n auction delete job kafka-init
```
```bash
kubectl -n auction delete pvc data-kafka-0
```
```bash
kubectl apply -k k8s
```
```bash
kubectl -n auction rollout restart deploy/api-server deploy/bid-worker
```

**ถ้า TC-16 FAIL ที่ข้อ `6 partitions ... (3)` และ `key hash says ...`:** แปลว่า topic `bid-requests` มีแค่ 1
partition เคสนี้เกิดตอน deploy ครั้งแรก ถ้า api-server หรือ bid-worker แตะ topic ก่อน Job `kafka-init` Kafka
จะสร้าง topic ให้เองแบบ 1 partition แล้ว `kafka-init` ก็ข้ามไปเพราะเห็นว่ามี topic อยู่แล้ว (ใน compose ไม่เกิด
เพราะ backend รอ kafka-init จบก่อนเริ่ม)

ตอนนี้แก้แล้ว 2 ชั้น:
- Kafka ตั้ง `KAFKA_NUM_PARTITIONS=6` ไว้ topic ที่สร้างเองจึงได้ 6 partition ด้วย
- `kafka-init` เช็คจำนวน partition แล้วขยายเป็น 6 ถ้ามีน้อยกว่า

เครื่องที่เคย deploy ไว้ก่อนแก้ ให้รัน `setup.ps1` อีกรอบ สคริปต์จะลบ Job เก่า, apply, ขยาย topic, restart
api-server กับ bid-worker แล้วเช็คว่าได้ 6 ให้ บรรทัดที่ต้องเห็นคือ `OK  topic bid-requests has 6 partitions`
ถ้าใช้ `kubectl` เอง ต้องลบ Job ก่อน apply เพราะแก้ template ของ Job ที่รันจบแล้วไม่ได้ (`field is immutable`):
```bash
kubectl -n auction delete job kafka-init
```
```bash
kubectl apply -k k8s
```
แล้วดูจำนวน partition (ต้องได้ `PartitionCount: 6`):
```bash
kubectl -n auction exec kafka-0 -- /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --describe --topic bid-requests
```
ถ้า log ของ Job (`kubectl -n auction logs job/kafka-init`) มีบรรทัด `grew bid-requests from 1 to 6` ให้
restart api-server กับ bid-worker ตามคำสั่งด้านบน จากนั้นรัน TC-16 ใหม่ ต้องขึ้น `(3,3,3,3,3,3)` และ `PASS: TC-16`

**ถ้าบิดแล้วราคาไม่ขยับ ไม่มี error และป้าย "กำลังประมูล" ค้างหลังหมดเวลา:** bid-worker อาจอยู่ใน consumer group
แต่ไม่ได้ partition เลย (เจอตอน demo บนเครื่องที่ติดตั้งใหม่) ตอนนี้มี 2 ชั้นกันไว้:
- `setup.ps1` ไม่ขึ้น READY จนกว่า bid-worker จะได้ครบ 6 partition บรรทัดที่ต้องเห็นคือ `OK  bid-worker reads all 6 partitions`
- bid-worker ตรวจตัวเองด้วย probe ทุก 5 วินาที ถ้าค้างเกิน 30 วินาทีจะ exit ให้ Kubernetes เปิดใหม่ (รายละเอียดใน
  [README หลัก](../README.md#bid-worker-ตรวจตัวเองว่ายังได้ข้อความจาก-kafka-probe))

ตรวจเองด้วยคำสั่งนี้ ทุกแถวของ `bid-requests` (partition 0–5) ต้องมี `CONSUMER-ID` ไม่ใช่ `-`
```bash
kubectl -n auction exec kafka-0 -- /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 --describe --group bid-worker
```
ถ้ามีแถวที่เป็น `-` ให้ restart bid-worker:
```bash
kubectl -n auction rollout restart deploy/bid-worker
```

**ลบทั้งหมด** (รวมข้อมูลใน PVC):
```bash
kubectl delete namespace auction
```

## Prometheus + Grafana

ต่างจาก compose ที่เขียนรายชื่อ `api-1:8080`, `api-2:8080` ไว้ใน `prometheus.yml` บน Kubernetes
Prometheus **ค้นหา pod เองผ่าน Kubernetes API** (`kubernetes_sd_configs`, `monitoring/prometheus.yml`) —
scrape ทุก pod ที่มี annotation `prometheus.io/scrape: "true"` ที่ port ใน `prometheus.io/port` (ใส่ไว้ที่
api-server และ bid-worker) pod ที่ HPA เพิ่มมาจึงถูกเก็บ metric ตั้งแต่วินาทีแรก และหายไปเองตอนถูกลบ
`count(up{job="api-server"} == 1)` จึงเป็นจำนวน pod ณ ตอนนั้น Prometheus ใช้ ServiceAccount ที่อ่าน pod
ใน namespace นี้ได้อย่างเดียว

Grafana มี 3 dashboard:

| Dashboard | แสดงอะไร |
|---|---|
| **Auction - Kubernetes Scaling** (ใหม่) | จำนวน api-server pod เทียบ min/max ของ HPA, CPU ต่อ pod (% ของ request 100m) เทียบเส้นเป้า 50%, request/s และ WebSocket ต่อ pod, latency p95/p99, HTTP 5xx, จำนวน VU ของ k6 — ทุกอย่างบนแกนเวลาเดียวกัน |
| Auction - Application Overview | เหมือน compose (บิดรับ/ปฏิเสธ, latency การตัดสินบิด ฯลฯ) |
| Auction - k6 Load Test | เหมือน compose — `run-k6.ps1` ส่ง metric ของ k6 เข้า Prometheus ให้อัตโนมัติ |

CPU ในกราฟมาจาก `process_cpu_seconds_total` ของแต่ละ pod ส่วน HPA ใช้ค่าจาก metrics-server ค่าใกล้เคียง
กันแต่ไม่เท่ากันเป๊ะ (ช่วงเวลาที่เฉลี่ยต่างกัน) — ใช้ดูแนวโน้มว่าทำไม HPA ถึงเพิ่ม pod

`monitoring/dashboards/app-overview.json` กับ `k6-load-test.json` เป็นสำเนาของไฟล์ใน
`deploy/grafana/provisioning/dashboards/json/` (kustomize อ่านไฟล์นอกโฟลเดอร์ `k8s/` ไม่ได้) แก้ที่ไหน
ต้องคัดลอกไปอีกที่ด้วย — CI job "Grafana dashboards in sync" จะ fail ถ้าสองชุดไม่ตรงกัน

## ทดสอบเอง

**ดู HPA ทำงานใน Grafana:** เปิด http://localhost:3000 → Dashboards → **Auction - Kubernetes Scaling**
แล้วยิงโหลด:
```powershell
powershell -ExecutionPolicy Bypass -File k8s\run-k6.ps1 -Script hpa_autoscale_load.js
```
ภายในไม่กี่สิบวินาทีจะเห็นกราฟ VU ของ k6 ขึ้น → CPU เฉลี่ยทะลุเส้น 50% → จำนวน pod ขึ้นเป็นขั้น 2 → 4 → 6
→ request กระจายไปทุก pod → พอโหลดหยุดจำนวน pod ค่อย ๆ ลดกลับเป็น 2 กราฟนี้เหมาะแคปใส่รายงาน (ตั้ง
ช่วงเวลามุมขวาบนให้ครอบช่วงที่รัน)

**ดู HPA ทำงานใน terminal:** เปิด PowerShell 2 หน้าต่าง หน้าต่างแรกดูสด:
```bash
kubectl -n auction get hpa,pods -w
```
หน้าต่างที่สองยิงโหลด 300 VU ต่อเนื่อง 2 นาทีจากภายใน cluster:
```powershell
powershell -ExecutionPolicy Bypass -File k8s\run-k6.ps1 -Script hpa_autoscale_load.js
```
จะเห็น CPU พุ่งเกิน 50% แล้ว pod `api-server` เพิ่มจาก 2 → 4 → 6 ภายในไม่กี่สิบวินาที พอโหลดหยุด
pod จะค่อย ๆ ลดกลับเหลือ 2 (ทีละตัว ประมาณนาทีละตัว) ปรับได้ด้วย `-Vus 500` หรือ `-Hold 5m`

**ดู self-healing:** ดูชื่อ pod แล้วลบทิ้งหนึ่งตัว Kubernetes จะสร้างตัวใหม่มาแทนทันที:
```bash
kubectl -n auction get pods -l app=api-server
```
```bash
kubectl -n auction delete pod <ชื่อ pod จากคำสั่งบน>
```
รัน `get pods` อีกครั้งจะเห็น pod ชื่อใหม่ที่ AGE ไม่กี่วินาที ถ้าเปิดหน้าประมูลค้างไว้ หน้าเว็บที่ต่ออยู่กับ pod
ที่ถูกลบจะ reconnect เองภายในไม่กี่วินาที และราคายังถูกต้อง

**TC-06, TC-08 ถึง TC-16 บน Kubernetes** (Node.js 22+):
```bash
cd loadtest
```
```powershell
$env:TARGET="k8s"; bash chaos/tc06_worker_crash_replay.sh
```
```powershell
$env:TARGET="k8s"; node chaos/tc08_scaleout_fanout.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc09_api_failover.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc10_kafka_restart.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc11_postgres_outage.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc12_redis_outage.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc13_close_with_backlog.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc14_deleted_item.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc15_redis_crash.mjs
```
```powershell
$env:TARGET="k8s"; node chaos/tc16_kafka_broker_failover.mjs
```
- ทุกตัวจะรอให้ HPA กลับมาที่ขั้นต่ำก่อนเริ่ม (อาจนานถึง 2–3 นาทีหลัง load test) เพราะ pod ที่ถูกลดระหว่างทดสอบจะทำให้
  viewer หลุด
- TC-06: force-delete pod ของ `bid-worker` → Kubernetes สร้างตัวใหม่เอง → Kafka ส่งบิดที่ยังไม่ commit ซ้ำให้
  ตัวใหม่ ตรวจว่า `bids` ครบไม่หาย
- TC-08: เพิ่ม `minReplicas` ของ HPA ขึ้น 1 ชั่วคราว → **HPA สร้าง pod ใหม่เอง** → ต่อเข้าแต่ละ pod ด้วย
  `kubectl port-forward` แล้วตรวจว่า pod ใหม่ได้ event ครบ → คืนค่า `minReplicas`
- TC-09: **force-delete** api-server pod ที่เก่าที่สุด (ไม่มี graceful shutdown) → ตรวจว่า viewer ที่หลุด
  ต่อใหม่ได้ราคาล่าสุด และ Kubernetes สร้าง pod มาแทนเอง
- TC-10 / TC-11: หยุด Kafka / Postgres ด้วย `kubectl scale statefulset kafka --replicas=0` (หรือ
  `postgres`) ระหว่างที่มีคนบิดอยู่ แล้วเปิดกลับด้วยจำนวนเดิม (Kafka `--replicas=3`, Postgres `--replicas=1`)
  ข้อมูลอยู่ใน PVC จึงไม่หาย ลองเองก็ได้
  ด้วยสองคำสั่งนี้ขณะเปิดหน้าประมูลไว้:
  ```bash
  kubectl -n auction scale statefulset postgres --replicas=0
  ```
  ```bash
  kubectl -n auction scale statefulset postgres --replicas=1
  ```
- TC-12: หยุด Redis แบบเดียวกัน (`redis`) TC-13: หยุด `bid-worker` จนเลยเวลาปิดด้วย
  `kubectl scale deployment bid-worker --replicas=0` TC-14: ลบสินค้าออกจาก Postgres ตรง ๆ
- TC-15: `docker kill -s KILL` container ของ `redis-0` TC-16: `docker kill -s KILL` broker Kafka ที่เป็น leader
  ของ partition ที่กำลังบิด แล้วตรวจว่าบิดต่อได้ก่อนที่มันจะ restart เสร็จ

**k6 test อื่นบน Kubernetes** — script ไหนใน `loadtest/k6` ก็รันใน cluster ได้:
```powershell
powershell -ExecutionPolicy Bypass -File k8s\run-k6.ps1 -Script tc03_stress_throttling.js
```
สคริปต์จะพิมพ์ `PASS`/`FAIL` ตอนจบและ exit 0/1 ตามผลของ k6

## ผลทดสอบระหว่างพัฒนา

| Test | ผล |
|---|---|
| TC-08 (pod ที่ HPA เพิ่ม) | 150/150 viewer บน 3 pod ได้ครบ, event เฉพาะคนรั่ว 0, latency p50 30ms / p95 38ms (ผ่าน port-forward) |
| TC-09 (force-delete pod) | หลุด 33/101 connection (pod ที่ถูกลบมี 1 ใน 3), ต่อใหม่ได้ราคาล่าสุดครบ 33/33 ใน ~1.3 วินาที, บิดหลังจากนั้นถึงครบ 100/100, Kubernetes สร้าง pod แทนเอง |
| HPA autoscale (300 VU, 2 นาที) | CPU 400%+ ของ request → **2 → 4 pod ภายใน ~5 วินาที → 6 pod** ภายใน ~1 นาที; โหลดหยุดแล้วลดกลับ 6 → 2 |
| HPA autoscale + Grafana (รอบหลังย้าย monitoring มา) | 414,938 request **fail 0**, p95 209ms; Prometheus เห็น pod สูงสุด 6 และ k6 VU 300 บนแกนเวลาเดียวกับ CPU ต่อ pod |
| TC-10 (Kafka หยุด 10 วินาที) | บิดตอนล่มได้ `service_unavailable` 4/4, **ไม่มีตัวไหนถูกรับทีหลัง** (ก่อนแก้: 6 ตัว), บิดได้อีกครั้ง 18 วินาทีหลังเปิด Kafka (ก่อนแก้: 37 วินาที), Postgres 7/7 ไม่ซ้ำ, viewer 20/20 |
| TC-11 (Postgres หยุด 15 วินาที) | บิดระหว่างล่มผ่าน 38/38 ช้าสุด **24ms** (ก่อนแก้: 1,865ms), `bids` 44/44 และ **`audit_log` 44/44** (ก่อนแก้: 5/35), Kafka lag 0 |
| TC-03 (2000 viewer) | connection สำเร็จ 9,574 ครั้ง **`ws_errors` 0** (ก่อนแก้ memory ของ nginx: 2,342) |
| HPA autoscale (รอบล่าสุด) | 449,156 request **fail 0**, p95 191ms; CPU 500% ของ request → 2 → 4 → 6 pod แล้วลดกลับทีละ pod |
| TC-12, TC-13, TC-14 | ผ่าน: Redis ล่มได้คำตอบทันที, บิดทันเวลาที่ค้างในคิวนับครบ 8/8, สินค้าถูกลบไม่กระทบสินค้าอื่น |
| ทุก test บน Kubernetes | TC-01 ถึง TC-14 ผ่านครบ 14/14 |

### รอบเก็บผลลงรายงาน (4–5 พ.ย. 2026, commit `0447dac` + ปรับ test)

| TC | ผล |
|---|---|
| TC-01 Fan-out | 500/500 ได้ `price_update`, กระจาย 248/252 บน 2 pod, ต่อ WebSocket p95 175ms |
| TC-02 Race Condition | บิด 150 พร้อมกันห่างกัน 4ms → accepted 1 / rejected (`bid_too_low`) 1 |
| TC-03 Stress (2000 **บัญชี**) | ต่อสำเร็จ 9,695 ครั้ง, `ws_errors` 0, บิด 193,900 = throttle 79,308 + ลง DB 114,592, ข้อความถูกทิ้ง 0, HPA 2→4 |
| TC-04 Sniping (1000 บัญชี) | 1,000 คนบิด 110 ภายใน 0.42s → ชนะ 1 / `bid_too_low` 999, ทุกคนได้ราคาใหม่ 1000/1000 |
| TC-05 Soft-close | บิดตอนเหลือ 90s ไม่เลื่อนเวลา, ตอนเหลือ 55s เลื่อนเป็นเวลาบิด + 60s, บิดผ่านหน้าเว็บตอนเหลือ 14s เลื่อนอีกรอบ, ปิดเองพร้อมผู้ชนะ |
| TC-06 Worker crash | force-delete `bid-worker` กลางทาง → pod ใหม่ใน ~3s, replay ครบ 30/30, `request_id` ไม่ซ้ำ |
| TC-07 Reconnect | ก่อนหลุด `sync` 100 → อีกบัญชีบิด 150 → ต่อใหม่ได้ `sync` 150 |
| TC-08 Scale-out | HPA 2→3, connection 51/50/51 ต่อ pod, ได้ครบ 50/50 ทุก pod รวม pod ใหม่, รั่ว 0, p95 22ms |
| TC-09 Failover | หลุด 48/101, ต่อใหม่ครบ 48/48 ใน ~1.25s ด้วยราคาถูกต้อง, pod ที่เหลือรับ 101 connection, K8s สร้าง pod แทนเอง |
| TC-10 Kafka | ตอนล่มได้ `service_unavailable` ใน 3s, ไม่มีบิดถูกรับทีหลัง, กลับมาเองใน 18.7s, DB 7/7 |
| TC-11 Postgres | บิดระหว่างล่ม 36/36 ช้าสุด 17ms, เขียนตามครบใน 10.8s, `bids`/`audit_log` 42/42, lag 0 |
| TC-12 Redis | ตอนล่ม 17/17 ได้คำตอบใน ≤1ms, กลับมาเองใน 2.3s, viewer 20/20 |
| TC-13 Close with backlog | บิดทันเวลาที่ค้างคิว accepted 8/8, ปิดทับบิด 0/8 |
| TC-14 Deleted item | บิดสินค้าอื่นลง DB 2/2, lag 0, บิดที่เขียนไม่ได้เป็น `bid.dropped` |
| TC-15 Redis crash *(7 พ.ย., หลังรอบเก็บผล)* | kill -9 (exit 137) ไม่เสียบิด, บิดได้อีกใน 0.8s, state ที่ล้าหลังถูกซ่อมจาก Postgres ใน 1.0s, key ที่หายสร้างใหม่ใน 0.4s, DB 7/7 |
| TC-10 Kafka *(7 พ.ย., หลังลดเวลารอ + 3 broker)* | หยุดทั้ง 3 broker 10 วินาที: กลับมาเองใน **7.7s** (เดิม 18.7s), ไม่มีบิดถูกรับทีหลัง, DB 7/7 |
| TC-16 Kafka broker failover *(7 พ.ย.)* | kill -9 leader → leader ใหม่ใน ~1.7s, บิดผ่านอีกครั้งใน 4–6s (1 ใน 9 รอบ 13.6s), บิดไม่ถูกปฏิเสธ, DB 39/39 ไม่ซ้ำ, broker กลับมา sync ใน ~20s |

วิธีรันแต่ละตัวพร้อมดึงหลักฐานจาก DB: ดู "เก็บผลลงรายงาน" ใน [`loadtest/README.md`](../loadtest/README.md)

**ปัญหาที่เจอจาก TC-03 (2000 viewer):** WebSocket handshake ล้มเหลว 2–3% เพราะ nginx worker ถูก kernel kill
(`worker process exited on signal 9`) จาก memory limit 128Mi ของ pod `frontend` — WebSocket ที่ proxy แต่ละเส้นถือ buffer
ของ nginx และ `worker_processes auto` เปิด worker ตามจำนวน core ของ node แก้โดยเพิ่ม limit เป็น 512Mi และตั้ง 2 worker
ปัญหานี้ไม่เคยโผล่ใน compose เพราะไม่ได้จำกัด memory

**ปัญหาที่เจอจากการ scale จริง:** รอบแรกของ HPA load test มี request ล้มเหลว 0.22% (763 จาก 345,626)
เป็น HTTP 500 ทั้งหมด เกิดหลัง HPA เพิ่มเป็น 6 pod — Postgres log ขึ้น `FATAL: sorry, too many clients
already` เพราะแต่ละ pod เปิด connection pool ได้ถึง 20 (ค่าตายตัวในโค้ด): 6 × 20 + bid-worker 20 = 140 เกิน
`max_connections` 100 แก้โดยให้ตั้งขนาด pool ผ่าน `POSTGRES_MAX_CONNS` ได้ และกำหนดงบไว้ใน
`api-server.yaml` (10 ต่อ pod) รอบที่สองที่โหลดเท่ากัน: **ล้มเหลว 0 จาก 357,050 request** ปัญหานี้ไม่เคย
โผล่ใน compose เพราะมี api-server แค่ 2 ตัวตายตัว (2 × 20 + 20 = 60)

## ข้อจำกัด

- **bid-worker ยัง scale ไม่ได้** (ตั้งใจ) — ความถูกต้องของการตัดสินบิดมาจาก consumer ตัวเดียวที่ทำงานทีละบิด
  ถ้าต้อง scale ในอนาคต แนวทางคือให้ worker หลายตัวแบ่ง Kafka partition กัน (key = `item_id` จึงยังเรียงลำดับ
  ต่อ item ได้) แต่ lifecycle (เปิด/ปิดการประมูล) ต้องมี leader election ก่อน
- Postgres, Redis เป็นตัวเดียว (ไม่มี replica) เหมือน compose; Kafka 3 broker แต่ทั้งหมดอยู่บน node เดียว
  เครื่องดับ = ทุกอย่างหยุด (ข้อมูลไม่หาย) HA จริงต้องใช้ cluster หลาย node
- pgAdmin ยังไม่ได้ย้ายมา K8s — ดู database ด้วย `kubectl -n auction exec postgres-0 -- psql -U auction`
- ยังไม่มี exporter ของ Postgres/Redis/Kafka (Grafana เห็นแค่ metric ของแอป) เช่นจำนวน connection
  ของ Postgres ยังต้องดูด้วย `psql` (คำสั่งในหัวข้อ "Scale อะไรบ้าง")
