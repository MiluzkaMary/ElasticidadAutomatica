# CloudManager

CloudManager es una aplicacion web en Go para administrar balanceadores HAProxy y servidores Debian en VirtualBox, con monitoreo de CPU y autoscaling automatico.

## 1. Requisitos previos

- Windows 11
- Oracle VirtualBox instalado
- Guest Additions instaladas en todas las VMs
- VBoxManage disponible en PATH
- Go 1.21 o superior
- Acceso SSH root por llave privada RSA

## 2. Preparacion de VMBase

1. Crear una VM Debian 13 CLI llamada `VMBase`.
2. Configurar red en adaptador puente (bridge).
3. Verificar que se puede entrar por SSH como root.
4. Copiar la llave publica de `C:\\Users\\Mary\\.ssh\\id_rsa.pub` en `/root/.ssh/authorized_keys` dentro de VMBase.
5. Confirmar que el disco principal de VMBase sea VDI en modo normal.
6. Verificar en PowerShell:
   ```powershell
   VBoxManage --version
   ```

## 3. Compilacion

Desde la carpeta del proyecto:

```powershell
go build -o gestor.exe
```

## 4. Primer uso paso a paso

1. Ejecutar `gestor.exe`.
2. Se abrira el navegador en `http://localhost:9090`.
3. Presionar **Nuevo Balanceador**.
4. Subir el ejecutable Linux y definir su puerto.
5. Confirmar para que se cree el balanceador.
6. Desde el balanceador, agregar servidores manualmente si se desea.
7. Verificar estado de VMs, CPU y eventos en el dashboard.

## 5. Como probar el autoscaler

1. En la seccion **Auto-Scaler**, activar el toggle.
2. Ajustar umbrales e intervalos.
3. Generar carga con **Simular carga** en uno o mas servidores.
4. Observar en el log cuando se agregan servidores automaticamente.
5. Detener la carga y observar scale-down cuando aplique.

## 6. Estructura del proyecto

- `main.go`: inicio de la aplicacion, embebido de static, arranque de HTTP.
- `config.go`: estructuras globales, estados y persistencia en `config.json`.
- `logger.go`: log central y broadcast SSE.
- `ssh.go`: cliente SSH y SCP manual.
- `vbox.go`: wrappers de VBoxManage.
- `haproxy.go`: lectura/escritura de `haproxy.cfg` y recarga.
- `vmsetup.go`: orquestacion completa de creacion de balanceadores/servidores.
- `monitor.go`: muestreo de CPU por SSH y promedio por historial.
- `autoscaler.go`: decisiones de scale-up/scale-down.
- `handlers.go`: API REST y SSE.
- `static/index.html`: interfaz principal.
- `static/style.css`: estilos y estados visuales.
- `static/app.js`: logica frontend, polling y acciones.
